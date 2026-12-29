package viewer

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"

	"github.com/the-fabri/consortium-viewer/internal/protocol"
)

// Observe sends one opening reply followed by complete SSE frames in order.
// The caller owns the reader's lifetime. Neither transport buffers a full feed.
func Observe(ctx context.Context, s *Session, generation string, start func(Reply) error, send func([]byte) error) {
	c, rejected := s.lookup(generation, false)
	if c == nil {
		start(rejected)
		return
	}
	ctx, cancel := c.requestContext(ctx)
	defer cancel()

	resp, err := c.client.OpenObserveStream(ctx)
	if err != nil {
		start(failure(http.StatusBadGateway, err.Error()))
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
		start(failure(resp.StatusCode, protocol.ExtractErrorMessage(body, http.StatusText(resp.StatusCode))))
		return
	}
	if start(Reply{Status: http.StatusOK}) != nil {
		return
	}

	const maxFrame = 16 << 20
	lines := bufio.NewScanner(resp.Body)
	lines.Buffer(make([]byte, 64*1024), maxFrame)
	var frame []byte
	for lines.Scan() {
		line := lines.Bytes()
		if len(frame)+len(line)+1 > maxFrame || ctx.Err() != nil {
			return
		}
		frame = append(frame, line...)
		frame = append(frame, '\n')
		if len(line) != 0 {
			continue
		}
		// Record permission before the UI can respond to the snapshot.
		if allowed, ok := snapshotPermission(frame); ok {
			s.mu.Lock()
			c.canParticipate = &allowed
			s.mu.Unlock()
		}
		if send(frame) != nil {
			return
		}
		// Wails queues the slice itself. The next event must use new storage.
		frame = nil
	}
	// A truncated frame is not an event. Both clients surface stream closure
	// and resynchronise from a new snapshot on an explicit reconnect.
}

func snapshotPermission(frame []byte) (bool, bool) {
	if !bytes.Contains(frame, []byte("snapshot")) {
		return false, false
	}
	var event []byte
	var data []byte
	for line := range bytes.Lines(frame) {
		if value, ok := bytes.CutPrefix(line, []byte("event:")); ok {
			event = bytes.TrimSpace(value)
		} else if value, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			data = append(data, value...)
		}
	}
	if !bytes.Equal(event, []byte("snapshot")) {
		return false, false
	}
	var permission struct {
		CanParticipate bool `json:"can_participate"`
	}
	if json.Unmarshal(data, &permission) != nil {
		return false, false
	}
	return permission.CanParticipate, true
}
