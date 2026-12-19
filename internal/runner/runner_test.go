package runner

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jtsang4/lanesh/internal/protocol"
)

// cmds returns OS-appropriate commands for the default shell.
func cmds() (echo, stderr, exit3, sleep, readLine string) { //nolint:unparam // exit3 is the same on every OS.
	if runtime.GOOS == "windows" {
		return "Write-Output hello", "[Console]::Error.WriteLine('oops')", "exit 3",
			"Start-Sleep -Seconds 30", "$l = [Console]::In.ReadLine(); Write-Output \"got $l\""
	}
	return "echo hello", "echo oops >&2", "exit 3", "sleep 30", "read l; echo \"got $l\""
}

func TestExecCapturesOutputAndExitCode(t *testing.T) {
	m := NewManager(Options{})
	echo, stderr, exit3, _, _ := cmds()
	ctx := context.Background()

	st, err := m.Start(ctx, protocol.ExecParams{Command: echo}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != protocol.JobExited || *st.ExitCode != 0 || strings.TrimSpace(st.Stdout) != "hello" {
		t.Fatalf("st = %+v", st)
	}

	st, _ = m.Start(ctx, protocol.ExecParams{Command: stderr}, "")
	if strings.TrimSpace(st.Stderr) != "oops" {
		t.Fatalf("stderr = %q", st.Stderr)
	}

	st, _ = m.Start(ctx, protocol.ExecParams{Command: exit3}, "")
	if *st.ExitCode != 3 {
		t.Fatalf("exit code = %d", *st.ExitCode)
	}
}

func TestLongJobContinuesInBackgroundAndCanBeKilled(t *testing.T) {
	exited := make(chan protocol.JobExitedEvent, 1)
	m := NewManager(Options{OnExit: func(e protocol.JobExitedEvent) { exited <- e }})
	_, _, _, sleep, _ := cmds()

	st, err := m.Start(context.Background(), protocol.ExecParams{Command: sleep, TimeoutMS: 300, Owner: "k1"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if st.Status != protocol.JobRunning || st.ExitCode != nil {
		t.Fatalf("st = %+v", st)
	}
	if got := m.List("", "k1"); len(got) != 1 || got[0].JobID != st.JobID {
		t.Fatalf("list = %+v", got)
	}
	if got := m.List("", "other"); len(got) != 0 {
		t.Fatalf("list other = %+v", got)
	}

	start := time.Now()
	killed, err := m.Kill(protocol.JobKillParams{JobID: st.JobID})
	if err != nil {
		t.Fatal(err)
	}
	if killed.Status != protocol.JobKilled || time.Since(start) > 6*time.Second {
		t.Fatalf("killed = %+v", killed)
	}
	// OnExit runs after close(j.done) so Kill never blocks on exit reporting.
	select {
	case ev := <-exited:
		if ev.JobID != st.JobID || ev.Status != protocol.JobKilled {
			t.Fatalf("exited = %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnExit")
	}
}

func TestBackgroundJobStdin(t *testing.T) {
	m := NewManager(Options{})
	_, _, _, _, readLine := cmds()
	st, err := m.Start(context.Background(), protocol.ExecParams{Command: readLine, Background: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Write(protocol.JobWriteParams{JobID: st.JobID, Data: "ping\n", CloseStdin: true}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		r, err := m.Read(context.Background(), protocol.JobReadParams{JobID: st.JobID})
		if err != nil {
			t.Fatal(err)
		}
		if r.EOF {
			if strings.TrimSpace(r.Data) != "got ping" {
				t.Fatalf("data = %q", r.Data)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("job did not finish")
}

func TestJobReadWaitsForOutput(t *testing.T) {
	m := NewManager(Options{})
	cmd := "sleep 1; echo late"
	if runtime.GOOS == "windows" {
		cmd = "Start-Sleep -Seconds 1; Write-Output late"
	}
	st, err := m.Start(context.Background(), protocol.ExecParams{Command: cmd, Background: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	r, err := m.Read(context.Background(), protocol.JobReadParams{JobID: st.JobID, WaitMS: 20_000})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r.Data, "late") && !r.EOF {
		t.Fatalf("read returned without output: %+v", r)
	}
	if time.Since(start) > 15*time.Second {
		t.Fatal("read waited for the full timeout")
	}
}

func TestJobFinishesWhenADescendantKeepsThePipes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("process groups are Unix-specific")
	}
	if _, err := exec.LookPath("perl"); err != nil {
		t.Skip("perl not available")
	}
	m := NewManager(Options{})
	// The descendant leaves the process group but keeps stdout open.
	st, err := m.Start(context.Background(), protocol.ExecParams{Command: "perl -e 'setpgrp(0,0); sleep 20' & echo started", TimeoutMS: 15_000}, "")
	if err != nil {
		t.Fatal(err)
	}
	if st.Status == protocol.JobRunning {
		t.Fatalf("job still running after its shell exited: %+v", st)
	}
	if !strings.Contains(st.Stdout, "started") {
		t.Fatalf("stdout = %q", st.Stdout)
	}
}

func TestPTYUnsupported(t *testing.T) {
	m := NewManager(Options{})
	if _, err := m.Start(context.Background(), protocol.ExecParams{Command: "x", PTY: true}, ""); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("err = %v", err)
	}
}

func TestRingAndInlineTruncation(t *testing.T) {
	r := newRing(10)
	_, _ = r.Write([]byte("0123456789abcdef"))
	data, start, total, dropped := r.ReadAt(0, 4)
	if string(data) != "6789" || start != 6 || total != 16 || dropped != 6 {
		t.Fatalf("got %q %d %d %d", data, start, total, dropped)
	}

	big := newRing(1 << 20)
	_, _ = big.Write([]byte(strings.Repeat("a", 500) + strings.Repeat("b", 500)))
	text, total, truncated := inline(big, "job_test1", "stdout", 100)
	if !truncated || total != 1000 || !strings.HasPrefix(text, strings.Repeat("a", 50)) ||
		!strings.HasSuffix(text, strings.Repeat("b", 50)) ||
		!strings.Contains(text, `900 bytes omitted (bytes 50-950; tail 950-1000 shown below); read with job_read job_id="job_test1" stream=stdout offset=50 limit=900`) {
		t.Fatalf("inline = %q", text)
	}

	// Small overruns below minInlineOmitBytes are returned in full rather than
	// replaced by an omission banner larger than the omitted bytes.
	near := newRing(1 << 20)
	_, _ = near.Write([]byte(strings.Repeat("z", 8100)))
	text, total, truncated = inline(near, "job_near", "stdout", 8000)
	if truncated || total != 8100 || len(text) != 8100 {
		t.Fatalf("small overrun should not truncate: trunc=%v total=%d len=%d", truncated, total, len(text))
	}

	// Multi-line output aligns head/tail cuts to newline boundaries.
	ml := newRing(1 << 20)
	var lines []string
	for i := range 100 {
		lines = append(lines, "line-"+strings.Repeat("x", 20)+string(rune('0'+i%10)))
	}
	_, _ = ml.Write([]byte(strings.Join(lines, "\n") + "\n"))
	text, _, truncated = inline(ml, "job_ml", "stdout", 400)
	if !truncated {
		t.Fatalf("expected multi-line truncation")
	}
	parts := strings.SplitN(text, "\n[lanesh] ", 2)
	if len(parts) != 2 {
		t.Fatalf("expected clean newline before omission marker: %q", text)
	}
	for _, l := range strings.Split(parts[0], "\n") {
		if !strings.HasPrefix(l, "line-") || len(l) != 26 {
			t.Fatalf("head line was sliced mid-line: %q", l)
		}
	}
	afterMarker := strings.SplitN(parts[1], "\n", 2)[1]
	for _, l := range strings.Split(strings.TrimSuffix(afterMarker, "\n"), "\n") {
		if !strings.HasPrefix(l, "line-") || len(l) != 26 {
			t.Fatalf("tail line was sliced mid-line: %q", l)
		}
	}

	// Bytes dropped from the buffer are reported, and not counted as omitted.
	small := newRing(200)
	_, _ = small.Write([]byte(strings.Repeat("x", 300) + strings.Repeat("y", 200)))
	text, _, _ = inline(small, "job_small", "stderr", 100)
	if !strings.HasPrefix(text, "[lanesh] 300 earlier bytes were dropped from the job's buffer\n") ||
		!strings.Contains(text, `100 bytes omitted (bytes 350-450; tail 450-500 shown below); read with job_read job_id="job_small" stream=stderr offset=350 limit=100`) {
		t.Fatalf("inline with dropped bytes = %q", text)
	}
}

func TestJobReadNegativeOffsetTail(t *testing.T) {
	m := NewManager(Options{})
	cmd := "printf '0123456789abcdef中文尾部\\n'; printf 'err-head-err-tail\\n' >&2"
	if runtime.GOOS == "windows" {
		cmd = "[Console]::Write('0123456789abcdef中文尾部' + \"`n\"); [Console]::Error.Write('err-head-err-tail' + \"`n\")"
	}
	st, err := m.Start(context.Background(), protocol.ExecParams{Command: cmd, TimeoutMS: 10_000}, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Read(context.Background(), protocol.JobReadParams{
		JobID: st.JobID, Stream: "stdout", Offset: -10,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r.EOF || !strings.HasSuffix(r.Data, "尾部\n") {
		t.Fatalf("tail stdout = %+v", r)
	}
	// Negative offset larger than total reads from start cleanly.
	rAll, err := m.Read(context.Background(), protocol.JobReadParams{
		JobID: st.JobID, Stream: "both", Offset: -9999, StderrOffset: -9,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rAll.Data, "0123456789") || !strings.Contains(rAll.StderrData, "err-tail") || strings.Contains(rAll.StderrData, "err-head") {
		t.Fatalf("tail both = %+v", rAll)
	}
	// stream="both" with negative offset and omitted stderr_offset tails BOTH streams.
	rBothDefault, err := m.Read(context.Background(), protocol.JobReadParams{
		JobID: st.JobID, Stream: "both", Offset: -9,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(rBothDefault.Data, "尾部\n") || !strings.Contains(rBothDefault.StderrData, "err-tail") || strings.Contains(rBothDefault.StderrData, "err-head") {
		t.Fatalf("tail both default stderr_offset = %+v", rBothDefault)
	}
	// stream="stderr" honors stderr_offset when offset is omitted.
	rStderrOff, err := m.Read(context.Background(), protocol.JobReadParams{
		JobID: st.JobID, Stream: "stderr", StderrOffset: -9,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rStderrOff.Data, "err-tail") || strings.Contains(rStderrOff.Data, "err-head") {
		t.Fatalf("stream=stderr with stderr_offset = %+v", rStderrOff)
	}
}

func TestRingWrapsAcrossWrites(t *testing.T) {
	r := newRing(8)
	var all []byte
	for _, chunk := range []string{"abc", "defgh", "ij", "klmnopqrst", "u"} {
		_, _ = r.Write([]byte(chunk))
		all = append(all, chunk...)
		want := all
		if len(want) > 8 {
			want = want[len(want)-8:]
		}
		data, total, dropped := r.Snapshot()
		if string(data) != string(want) || total != int64(len(all)) || dropped != int64(len(all)-len(want)) {
			t.Fatalf("after %q: data %q total %d dropped %d", chunk, data, total, dropped)
		}
	}
	data, start, _, _ := r.ReadAt(int64(len(all)-3), 2)
	if string(data) != "st" || start != int64(len(all)-3) {
		t.Fatalf("ReadAt = %q %d", data, start)
	}
}

func TestJobReadBothIdleExitMatch(t *testing.T) {
	m := NewManager(Options{})

	// 1. stream="both" captures stdout and stderr in one call; wait_until="exit" waits to completion.
	cmd := "echo out1; echo err1 >&2; sleep 0.2; echo out2; echo err2 >&2"
	if runtime.GOOS == "windows" {
		cmd = "Write-Output out1; [Console]::Error.WriteLine('err1'); Start-Sleep -Milliseconds 200; Write-Output out2; [Console]::Error.WriteLine('err2')"
	}
	st, err := m.Start(context.Background(), protocol.ExecParams{Command: cmd, Background: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := m.Read(context.Background(), protocol.JobReadParams{
		JobID: st.JobID, Stream: "both", WaitMS: 10_000, WaitUntil: "exit",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r.EOF || r.Status != protocol.JobExited || !strings.Contains(r.Data, "out1") || !strings.Contains(r.Data, "out2") ||
		!strings.Contains(r.StderrData, "err1") || !strings.Contains(r.StderrData, "err2") {
		t.Fatalf("both+exit = %+v", r)
	}

	// 2. match wakes as soon as readiness line appears without waiting for job exit.
	matchCmd := "echo booting; sleep 0.1; echo READY_ON_8080; sleep 30"
	if runtime.GOOS == "windows" {
		matchCmd = "Write-Output booting; Start-Sleep -Milliseconds 100; Write-Output READY_ON_8080; Start-Sleep -Seconds 30"
	}
	st2, err := m.Start(context.Background(), protocol.ExecParams{Command: matchCmd, Background: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.Kill(protocol.JobKillParams{JobID: st2.JobID}) })
	start := time.Now()
	r2, err := m.Read(context.Background(), protocol.JobReadParams{
		JobID: st2.JobID, Stream: "both", WaitMS: 15_000, Match: `READY_ON_\d+`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Matched || !strings.Contains(r2.Data, "READY_ON_8080") || r2.EOF || time.Since(start) > 10*time.Second {
		t.Fatalf("match = %+v elapsed=%v", r2, time.Since(start))
	}

	// 3. wait_until="idle" waits for a burst to finish and go quiet.
	idleCmd := "echo part1; sleep 0.1; echo part2; sleep 30"
	if runtime.GOOS == "windows" {
		idleCmd = "Write-Output part1; Start-Sleep -Milliseconds 100; Write-Output part2; Start-Sleep -Seconds 30"
	}
	st3, err := m.Start(context.Background(), protocol.ExecParams{Command: idleCmd, Background: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.Kill(protocol.JobKillParams{JobID: st3.JobID}) })
	r3, err := m.Read(context.Background(), protocol.JobReadParams{
		JobID: st3.JobID, Stream: "stdout", WaitMS: 10_000, WaitUntil: "idle", IdleMS: 400,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(r3.Data, "part1") || !strings.Contains(r3.Data, "part2") || r3.EOF {
		t.Fatalf("idle = %+v", r3)
	}
}

func TestSplitStreamBudgetAndCJKTokenCap(t *testing.T) {
	ob, eb := splitStreamBudget(10_000, 0, 6_500)
	if ob != 6_500 || eb != 0 {
		t.Fatalf("all stdout: %d %d", ob, eb)
	}
	ob, eb = splitStreamBudget(5_000, 5_000, 6_500)
	if ob != 3_250 || eb != 3_250 {
		t.Fatalf("balanced: %d %d", ob, eb)
	}
	// Dense CJK text both below and slightly above 8,000 bytes is consistently
	// capped by the token budget (monotonic across the 8,000 B boundary).
	for _, n := range []int{2600, 2750} {
		cjk := newRing(1 << 20)
		_, _ = cjk.Write([]byte(strings.Repeat("汉", n)))
		out, _, trunc := inline(cjk, "job_cjk", "stdout", DefaultMaxOutput)
		if !trunc || !strings.Contains(out, "bytes omitted") {
			t.Fatalf("n=%d: expected CJK token cap truncation, got len=%d trunc=%v", n, len(out), trunc)
		}
	}
}

func TestReadNegativeOffsetWithMatch(t *testing.T) {
	m := NewManager(Options{})

	// 1. Pattern already present in the last |offset| bytes matches immediately.
	cmd1 := "printf 'old_noise_line_000\\nREADY_NOW\\n'"
	if runtime.GOOS == "windows" {
		cmd1 = "Write-Output 'old_noise_line_000'; Write-Output 'READY_NOW'"
	}
	st1, err := m.Start(context.Background(), protocol.ExecParams{Command: cmd1, TimeoutMS: 10_000}, "")
	if err != nil {
		t.Fatal(err)
	}
	r1, err := m.Read(context.Background(), protocol.JobReadParams{
		JobID: st1.JobID, Stream: "stdout", Offset: -16, WaitMS: 2_000, Match: `READY_NOW`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r1.Matched || !strings.Contains(r1.Data, "READY_NOW") {
		t.Fatalf("existing tail match = %+v", r1)
	}

	// 2. Pattern arrives during wait followed by > |offset| extra output:
	// reading from watchOutOff preserves the matched line instead of skipping past it.
	cmd2 := "echo boot; sleep 0.1; echo MATCH_ME; printf '%0120d\\n' 0; sleep 30"
	if runtime.GOOS == "windows" {
		cmd2 = "Write-Output 'boot'; Start-Sleep -Milliseconds 100; Write-Output 'MATCH_ME'; Write-Output ('0' * 120); Start-Sleep -Seconds 30"
	}
	st2, err := m.Start(context.Background(), protocol.ExecParams{Command: cmd2, Background: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = m.Kill(protocol.JobKillParams{JobID: st2.JobID}) })
	r2, err := m.Read(context.Background(), protocol.JobReadParams{
		JobID: st2.JobID, Stream: "stdout", Offset: -20, WaitMS: 10_000, Match: `MATCH_ME`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !r2.Matched || !strings.Contains(r2.Data, "MATCH_ME") {
		t.Fatalf("arriving match with trailing burst = %+v", r2)
	}
}

func TestResolveStreamOffsetWrappedMidRune(t *testing.T) {
	// Ring size 10 holding 3-byte runes ("汉" * 5 = 15 bytes): dropped=5,
	// so byte 5 lands on a UTF-8 continuation byte (middle of the 2nd rune).
	r := newRing(10)
	_, _ = r.Write([]byte(strings.Repeat("汉", 5)))
	off := resolveStreamOffset(r, -100)
	data, _, _, dropped := r.ReadAt(off, 100)
	if dropped == 0 || off <= dropped {
		t.Fatalf("expected off > dropped (%d) to skip mid-rune bytes, got off=%d", dropped, off)
	}
	if !utf8.Valid(data) || !strings.HasPrefix(string(data), "汉") {
		t.Fatalf("wrapped tail not on valid UTF-8 boundary: %q (%x)", data, data)
	}
	// Bounds and ReadAt(off, 0) return metadata without copying buffered bytes.
	total, dropped2 := r.Bounds()
	if total != 15 || dropped2 != 5 {
		t.Fatalf("Bounds = (%d, %d), want (15, 5)", total, dropped2)
	}
	if zeroData, start, t2, d2 := r.ReadAt(0, 0); zeroData != nil || start != 5 || t2 != 15 || d2 != 5 {
		t.Fatalf("ReadAt(0, 0) = (%v, %d, %d, %d)", zeroData, start, t2, d2)
	}
	// ClampMillis must not overflow int64 on extreme values.
	if got := ClampMillis(math.MaxInt, MaxWait); got != MaxWait {
		t.Fatalf("ClampMillis(MaxInt, MaxWait) = %v, want %v", got, MaxWait)
	}
	if got := ClampMillis(-100, MaxWait); got != 0 {
		t.Fatalf("ClampMillis(-100, MaxWait) = %v, want 0", got)
	}
}

func fillSyntheticRunning(m *Manager, count int) []string {
	ids := make([]string, count)
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range count {
		id := fmt.Sprintf("job_synth_%d", i)
		ids[i] = id
		m.jobs[id] = &job{
			id:      id,
			started: time.Now(),
			status:  protocol.JobRunning,
			done:    make(chan struct{}),
			stdout:  newRing(64),
			stderr:  newRing(64),
		}
	}
	return ids
}

func TestStartConcurrentMaxRunningAndSlotRecovery(t *testing.T) {
	m := NewManager(Options{})
	echo, _, _, sleep, _ := cmds()
	synth := fillSyntheticRunning(m, MaxRunning-1)
	defer func() {
		m.mu.Lock()
		for _, id := range synth {
			delete(m.jobs, id)
		}
		m.mu.Unlock()
	}()

	// Failed Start (non-existent working directory) must release its reserved slot.
	badDir := filepath.Join(t.TempDir(), "missing")
	if _, err := m.Start(context.Background(), protocol.ExecParams{Command: echo}, badDir); err == nil || errors.Is(err, ErrTooMany) {
		t.Fatalf("expected start failure (not ErrTooMany), got %v", err)
	}
	m.mu.Lock()
	pending := m.pending
	m.mu.Unlock()
	if pending != 0 {
		t.Fatalf("pending = %d after failed start, want 0", pending)
	}

	// Synchronized concurrent Start calls must never admit more than MaxRunning.
	const callers = 16
	gate := make(chan struct{})
	var wg sync.WaitGroup
	var admitted, rejected atomic.Int32
	startedIDs := make(chan string, callers)
	for range callers {
		wg.Go(func() {
			<-gate
			st, err := m.Start(context.Background(), protocol.ExecParams{Command: sleep, Background: true}, "")
			switch {
			case err == nil:
				admitted.Add(1)
				startedIDs <- st.JobID
			case errors.Is(err, ErrTooMany):
				rejected.Add(1)
			default:
				t.Errorf("unexpected Start error: %v", err)
			}
		})
	}
	close(gate)
	wg.Wait()
	close(startedIDs)

	if admitted.Load() != 1 || rejected.Load() != callers-1 {
		t.Fatalf("admitted=%d rejected=%d, want 1 and %d", admitted.Load(), rejected.Load(), callers-1)
	}
	m.mu.Lock()
	running := m.runningLocked()
	m.mu.Unlock()
	if running != MaxRunning {
		t.Fatalf("running = %d, want %d", running, MaxRunning)
	}
	for id := range startedIDs {
		_, _ = m.Kill(protocol.JobKillParams{JobID: id})
	}
}

func TestShutdownFallbackAndKillLane(t *testing.T) {
	_, _, _, sleep, _ := cmds()

	// KillLane kills jobs in the target lane while leaving another lane running.
	mLane := NewManager(Options{})
	j1, err := mLane.Start(context.Background(), protocol.ExecParams{Command: sleep, Lane: "l1", Background: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	j2, err := mLane.Start(context.Background(), protocol.ExecParams{Command: sleep, Lane: "l2", Background: true}, "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = mLane.Kill(protocol.JobKillParams{JobID: j2.JobID}) })
	mLane.KillLane("l1")
	if got := mLane.List("l1", ""); len(got) != 1 || got[0].JobID != j1.JobID || got[0].Status != protocol.JobKilled {
		t.Fatalf("lane l1 after KillLane = %+v", got)
	}
	if got := mLane.List("l2", ""); len(got) != 1 || got[0].Status != protocol.JobRunning {
		t.Fatalf("lane l2 should still be running: %+v", got)
	}

	// Shutdown kills jobs even when j.group is nil and blocks subsequent Start calls.
	m := NewManager(Options{})
	sh, err := ResolveShell("")
	if err != nil {
		t.Fatal(err)
	}
	argv := sh.Args(sleep)
	cmd := exec.CommandContext(context.Background(), argv[0], argv[1:]...) //nolint:gosec // Test runs the resolved shell sleep command.
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	j := &job{
		id:      "job_nogroup",
		cmd:     cmd,
		started: time.Now(),
		status:  protocol.JobRunning,
		done:    make(chan struct{}),
		stdout:  newRing(64),
		stderr:  newRing(64),
	}
	m.mu.Lock()
	m.jobs[j.id] = j
	m.mu.Unlock()
	go m.wait(j, cmd)

	m.Shutdown()
	select {
	case <-j.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not terminate job with nil procGroup")
	}
	if status, _, _ := j.state(); status != protocol.JobKilled {
		t.Fatalf("status after Shutdown = %q, want %q", status, protocol.JobKilled)
	}
	if _, err := m.Start(context.Background(), protocol.ExecParams{Command: sleep, Background: true}, ""); err == nil {
		t.Fatal("Start after Shutdown must fail")
	}
}

func TestListZeroCopy(t *testing.T) {
	const bufSize = 1 << 20
	m := NewManager(Options{})
	stdout, stderr := newRing(2*bufSize), newRing(2*bufSize)
	chunk := []byte(strings.Repeat("x", bufSize))
	_, _ = stdout.Write(chunk)
	_, _ = stderr.Write(chunk)

	if text, total, trunc := inline(stdout, "job_zc", "stdout", 0); text != "" || total != bufSize || !trunc {
		t.Fatalf("inline(0) = (%q, %d, %v), want (\"\", %d, true)", text, total, trunc, bufSize)
	}

	m.mu.Lock()
	m.jobs["job_zc"] = &job{
		id:      "job_zc",
		started: time.Now(),
		status:  protocol.JobRunning,
		done:    make(chan struct{}),
		stdout:  stdout,
		stderr:  stderr,
	}
	m.mu.Unlock()

	got := m.List("", "")
	if len(got) != 1 || got[0].StdoutBytes != bufSize || got[0].StderrBytes != bufSize ||
		got[0].Stdout != "" || got[0].Stderr != "" || got[0].OutputTruncated {
		t.Fatalf("List = %+v", got)
	}

	const iters = 100
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range iters {
		res := m.List("", "")
		if len(res) != 1 || res[0].StdoutBytes != bufSize {
			t.Fatalf("List = %+v", res)
		}
	}
	runtime.ReadMemStats(&after)
	if perCall := (after.TotalAlloc - before.TotalAlloc) / iters; perCall > 64<<10 {
		t.Fatalf("List allocated %d bytes/call for %d bytes of buffered output", perCall, 2*bufSize)
	}
}
