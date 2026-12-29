package viewer

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/the-fabri/consortium-viewer/internal/protocol"
)

func connect(t *testing.T, s *Session, generation, host string) string {
	t.Helper()
	reply := s.Connect(generation, Credentials{Host: host, Key: "temporary-test-grant"})
	if reply.Status != 200 {
		t.Fatalf("connect: %v", reply)
	}
	return reply.Body.(Status).Generation
}

func TestObservationFramesRemainIndependentAfterSend(t *testing.T) {
	frames := []string{
		"event: snapshot\ndata: {\"can_participate\":true}\n\n",
		"event: message.created\ndata: {\"body\":\"한글\"}\n\n",
		"event: message.acknowledged\ndata: {\"acknowledged_at\":7}\n\n",
	}
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, strings.Join(frames, "")+"event: partial\ndata: {}")
	}))
	defer host.Close()
	s := New(t.Context())
	gen := connect(t, s, "", host.URL)
	req := protocol.ParticipantActionRequest{Action: "whoami"}
	if s.Participate(t.Context(), gen, req).Status != 401 {
		t.Fatal("participation before a snapshot")
	}
	var pending [][]byte
	Observe(t.Context(), s, gen, func(r Reply) error {
		if r.Status != 200 {
			t.Fatalf("open: %v", r)
		}
		return nil
	}, func(frame []byte) error {
		// The desktop transport queues slices by reference.
		pending = append(pending, frame)
		if allowed := s.Status(gen).Body.(Status).CanParticipate; allowed == nil || !*allowed {
			t.Fatal("permission not available when snapshot delivered")
		}
		return nil
	})
	if len(pending) != len(frames) {
		t.Fatalf("expected %d complete frames, got %d", len(frames), len(pending))
	}
	for i, frame := range pending {
		if string(frame) != frames[i] {
			t.Fatalf("frame %d changed after enqueue: %q", i, frame)
		}
	}
}

func TestReplacingSessionCancelsObservationAndRejectsOldCommands(t *testing.T) {
	started := make(chan struct{})
	done := make(chan struct{})
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "event: snapshot\ndata: {\"can_participate\":true}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer host.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s := New(ctx)
	gen := connect(t, s, "", host.URL)
	go func() {
		defer close(done)
		Observe(ctx, s, gen, func(Reply) error { return nil }, func([]byte) error { close(started); return nil })
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("did not receive snapshot")
	}
	next := connect(t, s, gen, "http://127.0.0.1:0")
	select {
	case <-done:
	case <-ctx.Done():
		t.Fatal("replacing the connection left an observer running")
	}
	if s.Disconnect(gen).Status != 409 || s.Status(gen).Status != 409 || s.History(ctx, gen, protocol.ObserveHistoryRequest{}).Status != 409 ||
		s.Participate(ctx, gen, protocol.ParticipantActionRequest{Action: "join"}).Status != 409 {
		t.Fatal("old generation accepted")
	}
	reply := s.Status(next)
	b, _ := json.Marshal(reply)
	if reply.Status != 200 || strings.Contains(string(b), "temporary-test-grant") || reply.Body.(Status).CanParticipate != nil {
		t.Fatal("replacement exposed credentials or retained permission")
	}
}
