package agent

import (
	"bufio"
	"context"
	"io"
	"log/slog"
	"time"
)

const (
	// maxLine bounds one streamed line; agent tool results can be large.
	maxLine = 16 * 1024 * 1024
	// initialLineBuffer is the scanner's starting buffer.
	initialLineBuffer = 64 * 1024
)

// StreamLines sends every line of r as an Event of the given kind and hands
// it to inspect (which may be nil), until r is exhausted. Empty lines are
// skipped. A read error is logged, not returned: the process exit code is the
// authoritative outcome.
func StreamLines(ctx context.Context, r io.Reader, kind EventKind, events chan<- Event, inspect func([]byte)) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, initialLineBuffer), maxLine)

	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}

		SendEvent(ctx, events, kind, string(line))

		if inspect != nil {
			inspect(line)
		}
	}

	if err := sc.Err(); err != nil {
		slog.WarnContext(ctx, "reading process output", "stream", kind, "error", err)
	}
}

// SendEvent delivers an event without blocking forever: if the consumer is
// gone and ctx is done, the event is dropped.
func SendEvent(ctx context.Context, events chan<- Event, kind EventKind, payload string) {
	ev := Event{Time: time.Now(), Kind: kind, Payload: payload}

	select {
	case events <- ev:
	case <-ctx.Done():
		select {
		case events <- ev:
		default:
		}
	}
}
