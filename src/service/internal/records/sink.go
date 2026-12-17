package records

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"sync"
)

// Sink writes a batch in order and must return promptly on cancellation.
// It must not modify or retain the batch slice after Write returns.
type Sink interface {
	Write(ctx context.Context, batch []Record) error
}

// Memory keeps records in insertion order. It is safe for concurrent use.
type Memory struct {
	mu      sync.Mutex
	records []Record
}

func NewMemory() *Memory { return &Memory{} }

func (m *Memory) Write(ctx context.Context, batch []Record) error {
	for _, r := range batch {
		if !r.valid() {
			return invalid("record", "expected a constructed record")
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	m.records = append(m.records, batch...)
	return nil
}

// Records returns a snapshot; changing the slice does not change the sink.
func (m *Memory) Records() []Record {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.records)
}

type jsonl struct {
	w       io.Writer
	partial bool
}

// JSONL encodes one versioned object per line. Call Write serially. After a
// partial write, the next record starts on a new line; readers may still see
// the isolated fragment. Use a destination with bounded writes: a plain
// io.Writer cannot be interrupted by context. File ownership and rotation
// stay with the caller.
func JSONL(w io.Writer) Sink { return &jsonl{w: w} }

func (s *jsonl) Write(ctx context.Context, batch []Record) error {
	for i, r := range batch {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, err := json.Marshal(r)
		if err != nil {
			return fmt.Errorf("encode record %d: %w", i, err)
		}
		line = append(line, '\n')
		separator := 0
		if s.partial {
			line = append([]byte{'\n'}, line...)
			separator = 1
		}
		n, err := s.w.Write(line)
		// No bytes written leaves the prior state intact. Writing only the
		// separator terminates the old fragment without starting a new one.
		if n > 0 {
			s.partial = n > separator && n < len(line)
		}
		if err == nil && n < len(line) {
			err = io.ErrShortWrite
		}
		if err != nil {
			return fmt.Errorf("write record %d: %w", i, err)
		}
	}
	return nil
}
