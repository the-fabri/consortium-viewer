package server_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/the-fabri/consortium-viewer/internal/protocol"
	"github.com/the-fabri/consortium-viewer/internal/server"
	"github.com/the-fabri/consortium-viewer/internal/updates"
	"github.com/the-fabri/consortium-viewer/web"
)

func runIsolatedCstm(t *testing.T, bin string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("cstm %v failed: %v\noutput: %s", args, err, string(out))
	}
	return string(out)
}

func waitForSSEEvent(t *testing.T, reader *bufio.Reader, wantEvent string, timeout time.Duration) string {
	t.Helper()
	type res struct {
		event string
		data  string
		err   error
	}
	ch := make(chan res, 1)
	go func() {
		for {
			var ev string
			var dataLines []string
			for {
				line, err := reader.ReadString('\n')
				if err != nil {
					ch <- res{err: err}
					return
				}
				line = strings.TrimRight(line, "\r\n")
				if line == "" {
					if len(dataLines) > 0 {
						data := strings.Join(dataLines, "\n")
						if ev == wantEvent {
							ch <- res{event: ev, data: data}
							return
						}
						ev = ""
						dataLines = nil
					}
					continue
				}
				if strings.HasPrefix(line, ":") {
					continue
				}
				if strings.HasPrefix(line, "event:") {
					ev = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
				} else if strings.HasPrefix(line, "data:") {
					dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
				}
			}
		}
	}()

	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("error waiting for SSE event %q: %v", wantEvent, r.err)
		}
		return r.data
	case <-time.After(timeout):
		t.Fatalf("timed out waiting for SSE event %q", wantEvent)
		return ""
	}
}

// TestRealCstmIntegration verifies the viewer proxy against a real development cstm binary
// inside a completely isolated 0700 temp directory (HOME + CSTM_HOME).
// Opt-in via CSTM_DEV_BIN=/path/to/cstm so default `go test ./...` stays hermetically isolated.
func TestRealCstmIntegration(t *testing.T) {
	cstmBin := strings.TrimSpace(os.Getenv("CSTM_DEV_BIN"))
	if cstmBin == "" {
		t.Skip("set CSTM_DEV_BIN to run isolated real cstm integration test")
	}
	absBin, err := filepath.Abs(cstmBin)
	if err != nil {
		t.Fatalf("resolve CSTM_DEV_BIN: %v", err)
	}

	tmpRoot, err := os.MkdirTemp("", "cstm-viewer-integ-*")
	if err != nil {
		t.Fatalf("create temp root: %v", err)
	}
	if err := os.Chmod(tmpRoot, 0o700); err != nil {
		t.Fatalf("chmod temp root: %v", err)
	}
	t.Cleanup(func() {
		_ = os.RemoveAll(tmpRoot)
	})

	tmpHome := filepath.Join(tmpRoot, "home")
	tmpCstmHome := filepath.Join(tmpRoot, "cstm_home")
	if err := os.Mkdir(tmpHome, 0o700); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	if err := os.Mkdir(tmpCstmHome, 0o700); err != nil {
		t.Fatalf("mkdir cstm_home: %v", err)
	}

	baseEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + tmpHome,
		"CSTM_HOME=" + tmpCstmHome,
		"XDG_CONFIG_HOME=" + filepath.Join(tmpHome, ".config"),
		"XDG_DATA_HOME=" + filepath.Join(tmpHome, ".local", "share"),
		"XDG_STATE_HOME=" + filepath.Join(tmpHome, ".local", "state"),
	}

	// 1. Seed isolated consortium + author agent.
	runIsolatedCstm(t, absBin, baseEnv, "create", "demo")
	runIsolatedCstm(t, absBin, baseEnv, "--session", "manual:fixture", "join", "demo", "--as", "writer")
	runIsolatedCstm(t, absBin, baseEnv, "--session", "manual:fixture", "rename", "author")

	obsKeyFile := filepath.Join(tmpRoot, "obs.key")
	partKeyFile := filepath.Join(tmpRoot, "part.key")
	runIsolatedCstm(t, absBin, baseEnv, "share", "demo", "--observer", "--out", obsKeyFile)
	runIsolatedCstm(t, absBin, baseEnv, "share", "demo", "--observer", "--participate", "--out", partKeyFile)

	obsKeyRaw, err := os.ReadFile(obsKeyFile)
	if err != nil {
		t.Fatalf("read obs key file: %v", err)
	}
	partKeyRaw, err := os.ReadFile(partKeyFile)
	if err != nil {
		t.Fatalf("read part key file: %v", err)
	}
	obsKey := strings.TrimSpace(string(obsKeyRaw))
	partKey := strings.TrimSpace(string(partKeyRaw))
	if len(obsKey) != 64 || len(partKey) != 64 || obsKey == partKey {
		t.Fatalf("failed to extract keys from cstm share output files")
	}

	// 2. Launch real `cstm serve --listen 127.0.0.1:0 --json-output`.
	serveCtx, cancelServe := context.WithCancel(context.Background())
	serveCmd := exec.CommandContext(serveCtx, absBin, "serve", "--listen", "127.0.0.1:0", "--json-output")
	serveCmd.Env = baseEnv
	stdout, err := serveCmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := serveCmd.Start(); err != nil {
		t.Fatalf("start cstm serve: %v", err)
	}
	t.Cleanup(func() {
		cancelServe()
		_ = serveCmd.Wait()
	})

	serveReader := bufio.NewReader(stdout)
	firstLine, err := serveReader.ReadString('\n')
	if err != nil {
		t.Fatalf("read cstm serve listening line: %v", err)
	}
	var listenInfo struct {
		Listening string `json:"listening"`
	}
	if err := json.Unmarshal([]byte(firstLine), &listenInfo); err != nil || listenInfo.Listening == "" {
		t.Fatalf("unexpected cstm serve startup output: %q (err=%v)", firstLine, err)
	}
	cstmURL := listenInfo.Listening
	if !strings.HasPrefix(cstmURL, "http://") && !strings.HasPrefix(cstmURL, "https://") {
		cstmURL = "http://" + cstmURL
	}
	t.Logf("isolated cstm dev server listening at %s", cstmURL)

	// Drain remaining serve stdout so it never blocks.
	go func() {
		for {
			if _, err := serveReader.ReadString('\n'); err != nil {
				return
			}
		}
	}()

	// 3. Start our local viewer proxy server.
	viewerSrv := server.New(web.StaticFS(), updates.New("devel", true))
	viewerHTTP := httptest.NewServer(viewerSrv)
	t.Cleanup(func() {
		viewerSrv.Close()
		viewerHTTP.Close()
	})
	client := viewerHTTP.Client()
	client.Timeout = 30 * time.Second

	// --- Scenario A: Observe-only key ---
	respA, bodyA := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/session", nil, map[string]string{
		"host": cstmURL,
		"key":  obsKey,
	})
	if respA.StatusCode != http.StatusOK {
		t.Fatalf("observe-only session failed (%d): %s", respA.StatusCode, bodyA)
	}
	if strings.Contains(string(bodyA), obsKey) {
		t.Fatal("observation key in session response")
	}
	tabA := newTab(t, respA, bodyA)

	ctxA, cancelA := context.WithCancel(context.Background())
	reqA, _ := http.NewRequestWithContext(ctxA, http.MethodGet, viewerHTTP.URL+"/api/observe/stream", nil)
	tabA.attach(reqA)
	streamA, err := client.Do(reqA)
	if err != nil {
		t.Fatalf("open observe-only stream: %v", err)
	}
	if streamA.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(streamA.Body)
		t.Fatalf("observe-only stream returned %d: %s", streamA.StatusCode, b)
	}
	readerA := bufio.NewReader(streamA.Body)
	snapAData := waitForSSEEvent(t, readerA, "snapshot", 5*time.Second)
	var snapA protocol.ObserveSnapshot
	if err := json.Unmarshal([]byte(snapAData), &snapA); err != nil {
		t.Fatalf("unmarshal snapshot A: %v (raw=%s)", err, snapAData)
	}
	if snapA.Name != "demo" || snapA.CanParticipate || snapA.ObserverCount != 1 || snapA.ServerVersion != "" {
		t.Fatalf("unexpected observe-only snapshot: %+v", snapA)
	}
	if len(snapA.Members) != 1 || snapA.Members[0].Alias != "author" {
		t.Fatalf("expected author member in snapshot, got %+v", snapA.Members)
	}
	authorMemberID := snapA.Members[0].ID
	t.Logf("author snapshot queue counts: pending_dms=%d sending_dms=%d", snapA.Members[0].PendingDMs, snapA.Members[0].SendingDMs)

	// Keep the snapshot boundary fixed as the history advances by one page.
	if snapA.Through == nil {
		t.Fatal("missing history boundary")
	}
	after := ""
	for i, kind := range []string{"member.joined", "member.renamed"} {
		req := map[string]any{"connection": snapA.Connection, "through": *snapA.Through, "limit": 1}
		if i != 0 {
			req["after"] = after
		}
		resp, body := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/observe/history", tabA, req)
		var page protocol.ObserveHistoryResponse
		if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &page) != nil || len(page.Items) != 1 || page.Items[0].Kind != kind {
			t.Fatalf("history page %d: %d %s", i, resp.StatusCode, body)
		}
		if i == 0 {
			if page.Next == nil {
				t.Fatal("first page has no cursor")
			}
			after = *page.Next
		} else if page.Next != nil {
			t.Fatal("unexpected extra history page")
		}
	}

	// Observe-only /api/participate must return 401.
	hDenied, _ := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabA, map[string]any{"action": "whoami"})
	if hDenied.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for observe-only /api/participate, got %d", hDenied.StatusCode)
	}

	// Close observe-only stream.
	cancelA()
	streamA.Body.Close()

	// --- Scenario B: Observe + Participate key ---
	respB, bodyB := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/session", nil, map[string]string{
		"host": cstmURL,
		"key":  partKey,
	})
	if respB.StatusCode != http.StatusOK {
		t.Fatalf("participate session failed (%d): %s", respB.StatusCode, bodyB)
	}
	if strings.Contains(string(bodyB), partKey) {
		t.Fatal("participation key in session response")
	}
	tabB := newTab(t, respB, bodyB)

	ctxB, cancelB := context.WithCancel(context.Background())
	reqB, _ := http.NewRequestWithContext(ctxB, http.MethodGet, viewerHTTP.URL+"/api/observe/stream", nil)
	tabB.attach(reqB)
	streamB, err := client.Do(reqB)
	if err != nil {
		t.Fatalf("open participate stream: %v", err)
	}
	if streamB.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(streamB.Body)
		t.Fatalf("participate stream returned %d: %s", streamB.StatusCode, b)
	}
	readerB := bufio.NewReader(streamB.Body)
	snapBData := waitForSSEEvent(t, readerB, "snapshot", 5*time.Second)
	var snapB protocol.ObserveSnapshot
	if err := json.Unmarshal([]byte(snapBData), &snapB); err != nil {
		t.Fatalf("unmarshal snapshot B: %v", err)
	}
	if !snapB.CanParticipate {
		t.Fatalf("expected can_participate=true, got %+v", snapB)
	}
	if snapB.ObserverCount > 1 {
		// Previous stream's TCP close can arrive asynchronously on the host; confirm observers.changed drops count to 1.
		obsData := waitForSSEEvent(t, readerB, "observers.changed", 3*time.Second)
		var obsEvt protocol.ObserversChangedEvent
		_ = json.Unmarshal([]byte(obsData), &obsEvt)
		if obsEvt.ObserverCount != 1 {
			t.Fatalf("expected observer_count=1 after previous observer closed, got %+v", obsEvt)
		}
	} else if snapB.ObserverCount != 1 {
		t.Fatalf("expected observer_count=1, got %+v", snapB)
	}

	// whoami before join -> null alias & member_id.
	wResp, wBody := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{"action": "whoami"})
	if wResp.StatusCode != http.StatusOK {
		t.Fatalf("whoami failed (%d): %s", wResp.StatusCode, wBody)
	}
	var who protocol.ParticipantWhoamiResponse
	_ = json.Unmarshal(wBody, &who)
	if who.Alias != nil || who.MemberID != nil {
		t.Fatalf("expected null alias/member_id before join, got %+v", who)
	}

	// Join as human "editor" and verify via whoami + live SSE member.joined.
	jResp, jBody := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{
		"action": "join",
		"alias":  "editor",
	})
	if jResp.StatusCode != http.StatusOK {
		t.Fatalf("join failed (%d): %s", jResp.StatusCode, jBody)
	}
	_, wBody2 := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{"action": "whoami"})
	var who2 protocol.ParticipantWhoamiResponse
	_ = json.Unmarshal(wBody2, &who2)
	if who2.Alias == nil || *who2.Alias != "editor" || who2.MemberID == nil {
		t.Fatalf("unexpected whoami after join: %+v", who2)
	}
	humanID := *who2.MemberID

	joinSSE := waitForSSEEvent(t, readerB, "member.joined", 5*time.Second)
	var joinEvt protocol.TimelineItem
	_ = json.Unmarshal([]byte(joinSSE), &joinEvt)
	if joinEvt.MemberID != humanID || joinEvt.Alias != "editor" || joinEvt.MemberKind != "human" || joinEvt.Delivery != "manual" {
		t.Fatalf("unexpected live member.joined payload: %s", joinSSE)
	}

	// Send DM from author -> editor via real cstm CLI.
	runIsolatedCstm(t, absBin, baseEnv, "--session", "manual:fixture", "send", "editor", "Hello from real cstm integration test with long text to verify preview and explicit ACK behavior.")

	dmSSE := waitForSSEEvent(t, readerB, "message.created", 5*time.Second)
	var createdDM protocol.TimelineItem
	_ = json.Unmarshal([]byte(dmSSE), &createdDM)
	if createdDM.Kind != "dm" || createdDM.From != "author" || createdDM.To != "editor" || createdDM.AcknowledgedAt != nil {
		t.Fatalf("unexpected live message.created payload: %s", dmSSE)
	}

	// Check inbox list (previews only -> must NOT record ACK).
	iResp, iBody := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{
		"action":    "inbox",
		"member_id": humanID,
		"limit":     32,
		"latest":    true,
	})
	if iResp.StatusCode != http.StatusOK {
		t.Fatalf("inbox list failed (%d): %s", iResp.StatusCode, iBody)
	}
	var inboxPage protocol.ParticipantInboxPage
	if err := json.Unmarshal(iBody, &inboxPage); err != nil {
		t.Fatalf("decode inbox page: %v (raw=%s)", err, string(iBody))
	}
	var foundDM *protocol.ParticipantInboxItem
	for i := range inboxPage.Items {
		if inboxPage.Items[i].ID == createdDM.ID {
			foundDM = &inboxPage.Items[i]
			break
		}
	}
	if foundDM == nil || foundDM.AcknowledgedAt != nil || foundDM.Preview == "" {
		t.Fatalf("expected unacknowledged preview DM in inbox, got %s", string(iBody))
	}

	// Explicitly open DM by id -> returns 1-item array with full body AND triggers SSE message.acknowledged.
	oResp, oBody := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{
		"action":    "inbox",
		"member_id": humanID,
		"id":        createdDM.ID,
	})
	if oResp.StatusCode != http.StatusOK {
		t.Fatalf("inbox open failed (%d): %s", oResp.StatusCode, oBody)
	}
	var opened []protocol.ParticipantInboxItem
	if err := json.Unmarshal(oBody, &opened); err != nil || len(opened) != 1 || opened[0].Body == "" || opened[0].AcknowledgedAt == nil {
		t.Fatalf("unexpected inbox open response: %s", string(oBody))
	}

	ackSSE := waitForSSEEvent(t, readerB, "message.acknowledged", 5*time.Second)
	var ackEvt protocol.MessageAcknowledgedEvent
	_ = json.Unmarshal([]byte(ackSSE), &ackEvt)
	if ackEvt.ID != createdDM.ID || ackEvt.AcknowledgedAt == 0 {
		t.Fatalf("unexpected message.acknowledged event: %s", ackSSE)
	}

	// Reply to author.
	rResp, rBody := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{
		"action":    "reply",
		"member_id": humanID,
		"id":        createdDM.ID,
		"body":      "Confirmed via Consortium Viewer!",
	})
	if rResp.StatusCode != http.StatusOK {
		t.Fatalf("reply failed (%d): %s", rResp.StatusCode, rBody)
	}
	replySSE := waitForSSEEvent(t, readerB, "message.created", 5*time.Second)
	var replyDM protocol.TimelineItem
	_ = json.Unmarshal([]byte(replySSE), &replyDM)
	if replyDM.ReplyTo == nil || *replyDM.ReplyTo != createdDM.ID {
		t.Fatalf("expected reply_to=%s in live event, got %s", createdDM.ID, replySSE)
	}

	// Test explicit ack on a second DM from author.
	runIsolatedCstm(t, absBin, baseEnv, "--session", "manual:fixture", "send", "editor", "Second DM for explicit ack")
	dm2SSE := waitForSSEEvent(t, readerB, "message.created", 5*time.Second)
	var dm2 protocol.TimelineItem
	_ = json.Unmarshal([]byte(dm2SSE), &dm2)

	ackResp, ackBody := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{
		"action":    "ack",
		"member_id": humanID,
		"id":        dm2.ID,
	})
	if ackResp.StatusCode != http.StatusOK {
		t.Fatalf("explicit ack failed (%d): %s", ackResp.StatusCode, ackBody)
	}
	ack2SSE := waitForSSEEvent(t, readerB, "message.acknowledged", 5*time.Second)
	var ack2Evt protocol.MessageAcknowledgedEvent
	_ = json.Unmarshal([]byte(ack2SSE), &ack2Evt)
	if ack2Evt.ID != dm2.ID || ack2Evt.AcknowledgedAt == 0 {
		t.Fatalf("unexpected second ack event: %s", ack2SSE)
	}

	// Send fresh DM to author including to_id (alias + member_id verification).
	sResp, sBody := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{
		"action":    "send",
		"member_id": humanID,
		"alias":     "author",
		"to_id":     authorMemberID,
		"body":      "Fresh DM from viewer with to_id",
	})
	if sResp.StatusCode != http.StatusOK {
		t.Fatalf("send with matching to_id failed (%d): %s", sResp.StatusCode, sBody)
	}

	// Verify mismatched to_id is rejected.
	mismatchResp, mismatchBody := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{
		"action":    "send",
		"member_id": humanID,
		"alias":     "author",
		"to_id":     "00000000-0000-4000-8000-000000000000",
		"body":      "Should fail mismatched to_id",
	})
	if mismatchResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for mismatched to_id on real cstm, got %d (%s)", mismatchResp.StatusCode, mismatchBody)
	}

	// Close SSE stream and confirm membership persists via whoami!
	cancelB()
	streamB.Body.Close()

	_, wBodyPersist := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{"action": "whoami"})
	var whoPersist protocol.ParticipantWhoamiResponse
	_ = json.Unmarshal(wBodyPersist, &whoPersist)
	if whoPersist.MemberID == nil || *whoPersist.MemberID != humanID {
		t.Fatalf("expected human membership to persist after closing stream, got %+v", whoPersist)
	}

	// Leave explicitly and verify whoami becomes null while observing still works.
	lResp, lBody := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{
		"action":    "leave",
		"member_id": humanID,
	})
	if lResp.StatusCode != http.StatusOK {
		t.Fatalf("leave failed (%d): %s", lResp.StatusCode, lBody)
	}
	_, wBodyAfterLeave := doJSON(t, client, http.MethodPost, viewerHTTP.URL+"/api/participate", tabB, map[string]any{"action": "whoami"})
	var whoAfterLeave protocol.ParticipantWhoamiResponse
	_ = json.Unmarshal(wBodyAfterLeave, &whoAfterLeave)
	if whoAfterLeave.Alias != nil || whoAfterLeave.MemberID != nil {
		t.Fatalf("expected null alias/member_id after leave, got %+v", whoAfterLeave)
	}

	// Reopen observe stream after leaving to verify observation still works and observer_count resets to 1.
	ctxC, cancelC := context.WithCancel(context.Background())
	defer cancelC()
	reqC, _ := http.NewRequestWithContext(ctxC, http.MethodGet, viewerHTTP.URL+"/api/observe/stream", nil)
	tabB.attach(reqC)
	streamC, err := client.Do(reqC)
	if err != nil {
		t.Fatalf("reopen observe stream after leave: %v", err)
	}
	defer streamC.Body.Close()
	readerC := bufio.NewReader(streamC.Body)
	snapCData := waitForSSEEvent(t, readerC, "snapshot", 5*time.Second)
	var snapC protocol.ObserveSnapshot
	_ = json.Unmarshal([]byte(snapCData), &snapC)
	if snapC.ObserverCount > 1 {
		var counts protocol.ObserversChangedEvent
		update := waitForSSEEvent(t, readerC, "observers.changed", 3*time.Second)
		if err := json.Unmarshal([]byte(update), &counts); err != nil {
			t.Fatal(err)
		}
		snapC.ObserverCount = counts.ObserverCount
	}
	if snapC.ObserverCount != 1 {
		t.Fatalf("expected observer_count=1 on fresh observe stream, got %+v", snapC)
	}
}
