package collector

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"google.golang.org/protobuf/proto"

	pb "github.com/jvoss/bgpexplorer/internal/gen/collectorv1"
)

const spoolExt = ".batch"

// batchID orders batches across restarts.
type batchID struct{ boot, seq uint64 }

func (b batchID) less(o batchID) bool {
	return b.boot < o.boot || (b.boot == o.boot && b.seq < o.seq)
}

type spoolEntry struct {
	id   batchID
	size int64
}

// Spool keeps unacknowledged batches on disk, one file each, so an outage of
// the server or the WAN loses no history. When it is full, Put blocks. That
// stalls the BGP sessions, which end by hold timer and resync later. The
// alternative, dropping batches, would leave the database silently wrong.
type Spool struct {
	dir     string
	limit   int64
	metrics *Metrics

	mu      sync.Mutex
	entries []spoolEntry
	bytes   int64
	closed  bool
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
		var id batchID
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
	m.spoolBytes.Set(float64(s.bytes))
	return s, nil
}

func (s *Spool) path(id batchID) string {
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
	size := int64(len(data))
	s.mu.Lock()
	for s.bytes > 0 && s.bytes+size > s.limit && !s.closed {
		ch := s.changed
		s.mu.Unlock()
		<-ch
		s.mu.Lock()
	}
	s.mu.Unlock()

	id := batchID{b.GetBootId(), b.GetSeq()}
	tmp := s.path(id) + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("write batch: %w", err)
	}
	if err := os.Rename(tmp, s.path(id)); err != nil {
		return fmt.Errorf("commit batch: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.entries = append(s.entries, spoolEntry{id: id, size: size})
	s.bytes += size
	s.signal()
	return nil
}

// Next returns the first batch after the given one, waiting for it to exist.
func (s *Spool) Next(ctx context.Context, after batchID) (*pb.Batch, error) {
	for {
		s.mu.Lock()
		i := sort.Search(len(s.entries), func(i int) bool { return after.less(s.entries[i].id) })
		ch := s.changed
		if i < len(s.entries) {
			id := s.entries[i].id
			s.mu.Unlock()
			b, err := s.read(id)
			if errors.Is(err, fs.ErrNotExist) {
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

func (s *Spool) read(id batchID) (*pb.Batch, error) {
	data, err := os.ReadFile(s.path(id))
	if err != nil {
		return nil, fmt.Errorf("read batch: %w", err)
	}
	b := &pb.Batch{}
	if err := proto.Unmarshal(data, b); err != nil {
		return nil, fmt.Errorf("decode batch: %w", err)
	}
	return b, nil
}

// Ack deletes every batch up to and including id.
func (s *Spool) Ack(id batchID) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for n < len(s.entries) && !id.less(s.entries[n].id) {
		_ = os.Remove(s.path(s.entries[n].id))
		s.bytes -= s.entries[n].size
		n++
	}
	if n > 0 {
		s.entries = append([]spoolEntry(nil), s.entries[n:]...)
		s.metrics.acked.Add(float64(n))
		s.signal()
	}
}

// Close releases blocked writers.
func (s *Spool) Close() {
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
