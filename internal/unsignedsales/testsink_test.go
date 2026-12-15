package unsignedsales

import "context"

// TestSink records batches; Err (if set) is returned instead of success.
type TestSink struct {
	Batches []Batch
	Err     error
	// Block, if set, is waited on (or ctx) before returning, to model a hang.
	Block chan struct{}
}

// Send implements UnsignedSalesSink.
func (t *TestSink) Send(ctx context.Context, b Batch) error {
	if t.Block != nil {
		select {
		case <-t.Block:
		case <-ctx.Done():
			return &SendError{Code: "timeout"}
		}
	}
	if t.Err != nil {
		return t.Err
	}
	t.Batches = append(t.Batches, b)
	return nil
}
