package collector

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/protobuf/proto"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

const spoolExt = ".batch"

// BatchID orders batches across restarts.
type BatchID struct{ boot, seq uint64 }

// NewBatchID names the batch a server acknowledged.
func NewBatchID(boot, seq uint64) BatchID { return BatchID{boot, seq} }

func (b BatchID) less(o BatchID) bool {
	return b.boot < o.boot || (b.boot == o.boot && b.seq < o.seq)
}

type spoolEntry struct {
	id   BatchID
	size int64
	at   time.Time // Zero if an earlier run wrote it.
}

// Spool keeps unacknowledged batches on disk, one file each, so an outage of
// the server or the WAN loses no history. When it is full, Put blocks. That
// stalls the BGP sessions, which end by hold timer and resync later. The
// alternative, dropping batches, would leave the database silently wrong.
type Spool struct {
	dir     string
	limit   int64
	metrics *Metrics
	loss    func()

	mu      sync.Mutex
	entries []spoolEntry
	bytes   int64
	acked   time.Time     // The last time.
	took    time.Duration // What a batch took to store lately.
	closed  bool
	clock   uint64        // Newest time given to a change.
	saved   uint64        // The same, as on disk.
	changed chan struct{} // Closed and replaced whenever the contents change.
}

// OpenSpool loads batches left by an earlier run.
func OpenSpool(dir string, limit int64, m *Metrics) (*Spool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create spool: %w", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read spool: %w", err)
	}
	s := &Spool{dir: dir, limit: limit, metrics: m, changed: make(chan struct{})}
	for _, f := range files {
		if strings.HasSuffix(f.Name(), ".tmp") { // Interrupted write.
			_ = os.Remove(filepath.Join(dir, f.Name()))
			continue
		}
		var id BatchID
		if _, err := fmt.Sscanf(f.Name(), "%020d-%020d"+spoolExt, &id.boot, &id.seq); err != nil {
			continue
		}
		info, err := f.Info()
		if err != nil {
			return nil, fmt.Errorf("stat spool file: %w", err)
		}
		s.entries = append(s.entries, spoolEntry{id: id, size: info.Size()})
		s.bytes += info.Size()
	}
	sort.Slice(s.entries, func(i, j int) bool { return s.entries[i].id.less(s.entries[j].id) })
	if data, err := os.ReadFile(filepath.Join(dir, clockFile)); err == nil { //nolint:gosec // inside the spool directory
		s.saved, _ = strconv.ParseUint(strings.TrimSpace(string(data)), 10, 64)
		s.clock = s.saved
	}
	m.spoolBytes.Set(float64(s.bytes))
	return s, nil
}

const (
	clockFile = "clock"
	clockStep = uint64(10 * time.Second)
)

// Start returns the time from which a collector that starts now counts. That is
// now, unless the clock is behind what an earlier run said already.
func (s *Spool) Start(now uint64) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.entries); n > 0 {
		now = max(now, s.entries[n-1].id.boot+1)
	}
	if now < s.saved {
		now = s.saved + clockStep // The file may be that much behind.
	}
	return now
}

// tell remembers the time of a batch, now and then on disk.
func (s *Spool) tell(b *pb.Batch) {
	t := b.GetBootId()
	if n := len(b.GetRoutes()); n > 0 {
		t = max(t, b.GetRoutes()[n-1].GetSeq())
	}
	if n := len(b.GetControls()); n > 0 {
		t = max(t, b.GetControls()[n-1].GetSeq())
	}
	s.mu.Lock()
	s.clock = max(s.clock, t)
	due := s.clock >= s.saved+clockStep
	s.mu.Unlock()
	if due {
		s.saveClock()
	}
}

func (s *Spool) saveClock() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clock == s.saved {
		return
	}
	path := filepath.Join(s.dir, clockFile)
	if writeSync(path+".tmp", []byte(strconv.FormatUint(s.clock, 10))) == nil && os.Rename(path+".tmp", path) == nil {
		s.saved = s.clock
	}
}

func (s *Spool) path(id BatchID) string {
	return filepath.Join(s.dir, fmt.Sprintf("%020d-%020d%s", id.boot, id.seq, spoolExt))
}

func (s *Spool) signal() {
	close(s.changed)
	s.changed = make(chan struct{})
	s.metrics.spoolBytes.Set(float64(s.bytes))
}

// Put writes a batch, waiting while the spool is full.
func (s *Spool) Put(b *pb.Batch) error {
	data, err := proto.Marshal(b)
	if err != nil {
		return fmt.Errorf("encode batch: %w", err)
	}
	s.tell(b)
	size := int64(len(data))
	s.mu.Lock()
	for s.bytes > 0 && s.bytes+size > s.limit && !s.closed {
		ch := s.changed
		s.mu.Unlock()
		<-ch
		s.mu.Lock()
	}
	s.mu.Unlock()

	id := BatchID{b.GetBootId(), b.GetSeq()}
	// A disk that is full or gone is like a spool that is full: waiting keeps
	// the database right, and dropping the batch would not.
	for wait := minBackoff; ; wait = min(2*wait, maxBackoff) {
		if err = s.write(id, data); err == nil {
			break
		}
		s.metrics.spoolErrors.Inc()
		if !s.pause(wait) {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, spoolEntry{id: id, size: size, at: time.Now()})
	s.bytes += size
	s.signal()
	return nil
}

func (s *Spool) write(id BatchID, data []byte) error {
	tmp := s.path(id) + ".tmp"
	if err := writeSync(tmp, data); err != nil {
		_ = os.Remove(tmp) // Frees what a full disk did take.
		return err
	}
	if err := os.Rename(tmp, s.path(id)); err != nil {
		return fmt.Errorf("commit batch: %w", err)
	}
	return nil
}

// pause waits, and reports false once the spool is closed.
func (s *Spool) pause(d time.Duration) bool {
	end := time.After(d)
	for {
		s.mu.Lock()
		closed, ch := s.closed, s.changed
		s.mu.Unlock()
		if closed {
			return false
		}
		select {
		case <-end:
			return true
		case <-ch: // Closed, or space was freed.
			return !s.isClosed()
		}
	}
}

func (s *Spool) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// OnLoss sets what is called when a batch that waited cannot be read any more.
func (s *Spool) OnLoss(f func()) { s.loss = f }

// has says whether a batch still waits.
func (s *Spool) has(id BatchID) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.entries, func(e spoolEntry) bool { return e.id == id })
}

// Next returns the first batch after the given one, waiting for it to exist.
func (s *Spool) Next(ctx context.Context, after BatchID) (*pb.Batch, error) {
	for {
		s.mu.Lock()
		i := sort.Search(len(s.entries), func(i int) bool { return after.less(s.entries[i].id) })
		ch := s.changed
		if i < len(s.entries) {
			id, size := s.entries[i].id, s.entries[i].size
			s.mu.Unlock()
			b, err := s.read(id)
			if size > MaxMessageSize { // The server would refuse it for ever.
				err = errDamaged
			}
			if errors.Is(err, errDamaged) {
				// Sending it again and again would hold back everything after
				// it. Keep the file for inspection and move on.
				s.metrics.damaged.Inc()
				_ = os.Rename(s.path(id), s.path(id)+".damaged")
			}
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errDamaged) {
				if s.loss != nil && s.has(id) { // It is not one that was stored meanwhile.
					s.loss()
				}
				after = id
				continue
			}
			return b, err
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("wait for batch: %w", ctx.Err())
		case <-ch:
		}
	}
}

func (s *Spool) read(id BatchID) (*pb.Batch, error) {
	data, err := os.ReadFile(s.path(id))
	if err != nil {
		return nil, fmt.Errorf("read batch: %w", err)
	}
	b := &pb.Batch{}
	if err := proto.Unmarshal(data, b); err != nil || b.GetBootId() != id.boot || b.GetSeq() != id.seq {
		return nil, errDamaged
	}
	return b, nil
}

var errDamaged = errors.New("spool file is damaged")

// writeSync writes a file that survives a power failure right after.
func writeSync(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600) //nolint:gosec // inside the spool directory
	if err != nil {
		return fmt.Errorf("create batch file: %w", err)
	}
	_, err = f.Write(data)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("write batch: %w", err)
	}
	return nil
}

// Ack deletes every batch up to and including id.
func (s *Spool) Ack(id BatchID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for n < len(s.entries) && !id.less(s.entries[n].id) {
		_ = os.Remove(s.path(s.entries[n].id))
		s.bytes -= s.entries[n].size
		n++
	}
	if n > 0 {
		s.measure(s.entries[n-1].at, n)
		s.entries = append([]spoolEntry(nil), s.entries[n:]...)
		s.metrics.acked.Add(float64(n))
		s.signal()
	}
}

// measure notes what storing n batches took, without the time in which the last
// one waited for others.
func (s *Spool) measure(put time.Time, n int) {
	now := time.Now()
	if !put.IsZero() {
		if s.acked.After(put) {
			put = s.acked
		}
		s.took = (s.took + now.Sub(put)/time.Duration(n)) / 2
	}
	s.acked = now
}

// Took returns how long the server took to store a batch lately.
func (s *Spool) Took() time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.took
}

// Close releases blocked writers.
func (s *Spool) Close() {
	s.saveClock()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	s.signal()
}

// Pending returns the number of unacknowledged batches.
func (s *Spool) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.entries)
}
