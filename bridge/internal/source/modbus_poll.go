package source

import "context"

// ModbusPoll belongs to a single synchronous Fetch chain, including fallback.
// The runner copies it into poll state only after the chain returns.
type ModbusPoll struct {
	Attempted bool
	Requests  int
}

type modbusPollKey struct{}

func TrackModbusRequests(ctx context.Context) (context.Context, *ModbusPoll) {
	poll := &ModbusPoll{}
	return context.WithValue(ctx, modbusPollKey{}, poll), poll
}

// RecordModbusRequests preserves the count even if a different source supplies
// the snapshot or the whole poll fails. One-shot fetches need no tracker.
func RecordModbusRequests(ctx context.Context, sent int) {
	if poll, ok := ctx.Value(modbusPollKey{}).(*ModbusPoll); ok {
		poll.Attempted = true
		poll.Requests += sent
	}
}
