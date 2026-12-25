package collector

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/encoding/gzip"
	"google.golang.org/grpc/keepalive"
	"google.golang.org/grpc/status"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
	"github.com/jvoss/bgpexplorer/internal/join"
)

const (
	// MaxMessageSize bounds one batch on the wire, for both ends.
	MaxMessageSize = 64 << 20

	maxInFlight = 16
	minBackoff  = 500 * time.Millisecond
	maxBackoff  = 30 * time.Second
)

// Uplink ships spooled batches to the server.
type Uplink struct {
	target  string
	creds   credentials.TransportCredentials
	hello   *pb.Hello
	spool   *Spool
	metrics *Metrics
	log     *slog.Logger
	manage  func(*pb.Config) *pb.ConfigStatus
	admit   func(context.Context) error

	mu   sync.Mutex
	send func(*pb.StreamRequest) error // Nil while not connected.
}

// OnConnect sets what has to succeed before each connection. If it returns
// join.ErrDenied, Run ends with it.
func (u *Uplink) OnConnect(f func(context.Context) error) { u.admit = f }

// Report tells the server about a change, if it is there. When it comes back,
// it asks anyway.
func (u *Uplink) Report(s *pb.ConfigStatus) {
	u.mu.Lock()
	send := u.send
	u.mu.Unlock()
	if send != nil {
		_ = send(&pb.StreamRequest{Body: &pb.StreamRequest_ConfigStatus{ConfigStatus: s}})
	}
}

func (u *Uplink) use(send func(*pb.StreamRequest) error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.send = send
}

// OnConfig sets what applies a configuration from the server.
func (u *Uplink) OnConfig(f func(*pb.Config) *pb.ConfigStatus) { u.manage = f }

// NewUplink returns an uplink to a server address.
func NewUplink(target string, creds credentials.TransportCredentials, hello *pb.Hello, s *Spool, m *Metrics, log *slog.Logger) *Uplink {
	return &Uplink{target: target, creds: creds, hello: hello, spool: s, metrics: m, log: log}
}

// Run keeps a stream open until the context ends.
func (u *Uplink) Run(ctx context.Context) error {
	conn, err := grpc.NewClient(u.target,
		grpc.WithTransportCredentials(u.creds),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 30 * time.Second, Timeout: 10 * time.Second}),
		grpc.WithDefaultCallOptions(grpc.UseCompressor(gzip.Name), grpc.MaxCallSendMsgSize(MaxMessageSize)))
	if err != nil {
		return fmt.Errorf("create server client: %w", err)
	}
	defer func() { _ = conn.Close() }()

	client := pb.NewCollectorServiceClient(conn)
	backoff := minBackoff
	for {
		var progress bool
		err := u.admitted(ctx)
		if err == nil {
			progress, err = u.stream(ctx, client)
		}
		u.metrics.connected.Set(0)
		if s := status.Convert(err); s.Code() == codes.PermissionDenied && s.Message() == join.Denied {
			err = join.ErrDenied
		}
		if errors.Is(err, join.ErrDenied) && ctx.Err() == nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
		if progress {
			backoff = minBackoff
		}
		wait := backoff/2 + rand.N(backoff) //nolint:gosec // jitter, not a secret
		u.log.Warn("lost connection to server", "error", err, "retry_in", wait, "pending", u.spool.Pending())
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(wait):
		}
		backoff = min(backoff*2, maxBackoff)
	}
}

func (u *Uplink) admitted(ctx context.Context) error {
	if u.admit == nil {
		return nil
	}
	return u.admit(ctx)
}

// stream runs one connection. progress reports whether any batch was stored.
func (u *Uplink) stream(ctx context.Context, client pb.CollectorServiceClient) (progress bool, err error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, err := client.Stream(ctx)
	if err != nil {
		return false, fmt.Errorf("open stream: %w", err)
	}
	if err := st.Send(&pb.StreamRequest{Body: &pb.StreamRequest_Hello{Hello: u.hello}}); err != nil {
		return false, fmt.Errorf("send hello: %w", err)
	}

	var sending sync.Mutex // A stream allows one sender at a time.
	send := func(r *pb.StreamRequest) error {
		sending.Lock()
		defer sending.Unlock()
		return st.Send(r)
	}
	u.use(send)
	defer u.use(nil)
	slots := make(chan struct{}, maxInFlight)
	recvErr := make(chan error, 1)
	acked := false
	go func() {
		defer cancel() // Unblocks the sender when the server goes away.
		for {
			resp, err := st.Recv()
			if err != nil {
				recvErr <- err
				return
			}
			if cfg := resp.GetConfig(); cfg != nil {
				if u.manage != nil {
					if s := u.manage(cfg); s != nil {
						// If this fails, so does the next receive.
						_ = send(&pb.StreamRequest{Body: &pb.StreamRequest_ConfigStatus{ConfigStatus: s}})
					}
				}
				continue
			}
			if resp.GetAckSeq() == 0 { // Acknowledges the hello.
				u.metrics.connected.Set(1)
				u.log.Info("connected to server", "server", u.target)
				continue
			}
			acked = true
			u.spool.Ack(NewBatchID(resp.GetAckBootId(), resp.GetAckSeq()))
			<-slots
		}
	}()

	err = u.sendAll(ctx, send, slots)
	cancel()
	// The receiver holds the server's status, which explains more than the
	// sender's EOF.
	if rerr := <-recvErr; err == nil || !errors.Is(rerr, context.Canceled) {
		err = rerr
	}
	return acked, err
}

func (u *Uplink) sendAll(ctx context.Context, send func(*pb.StreamRequest) error, slots chan struct{}) error {
	var last BatchID
	for {
		b, err := u.spool.Next(ctx, last)
		if err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("send batch: %w", ctx.Err())
		case slots <- struct{}{}:
		}
		if err := send(&pb.StreamRequest{Body: &pb.StreamRequest_Batch{Batch: b}}); err != nil {
			return fmt.Errorf("send batch: %w", err)
		}
		last = BatchID{b.GetBootId(), b.GetSeq()}
	}
}
