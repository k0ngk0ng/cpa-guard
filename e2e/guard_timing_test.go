package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func checkTimelineScale(t *testing.T, page string) {
	t.Helper()
	_, tail, found := strings.Cut(page, `<ol class="steps">`)
	steps, _, _ := strings.Cut(tail, "</ol>")
	times := regexp.MustCompile(`<time title="([^"]+)"`).FindAllStringSubmatch(html.UnescapeString(steps), -1)
	points := regexp.MustCompile(`--from:([0-9.]+)%;--at:([0-9.]+)%`).FindAllStringSubmatch(steps, -1)
	if !found || len(times) < 2 || len(points) != len(times) || len(points) != strings.Count(steps, "<li") {
		t.Fatalf("missing timeline events or positions: %d timestamps, %d points", len(times), len(points))
	}
	stamps := make([]time.Time, len(times))
	for i, match := range times {
		var err error
		stamps[i], err = time.Parse(time.RFC3339Nano, match[1])
		if err != nil {
			t.Fatal(err)
		}
	}
	total := stamps[len(stamps)-1].Sub(stamps[0])
	previous := 0.0
	for i, match := range points {
		from, err := strconv.ParseFloat(match[1], 64)
		at, parseErr := strconv.ParseFloat(match[2], 64)
		if err != nil || parseErr != nil || from != previous || at < from || at > 100 {
			t.Fatalf("invalid timeline segment %d: %f to %f after %f", i, from, at, previous)
		}
		elapsed := stamps[i].Sub(stamps[0])
		if math.Abs(float64(elapsed)-float64(total)*at/100) > float64(50*time.Microsecond)+float64(total)/100000 {
			t.Fatalf("point %d at %.5f%% disagrees with elapsed %v of %v", i, at, elapsed, total)
		}
		previous = at
	}
	if total > 0 && previous != 100 {
		t.Fatal("timeline does not reach the snapshot or finish time", previous)
	}
}

type timingLog struct {
	Event               string
	Outcome             string
	CompletedAt         time.Time  `json:"completed_at"`
	ResponseCompletedAt *time.Time `json:"response_completed_at"`
	Duration            float64    `json:"duration_ms"`
	Upstream            float64    `json:"upstream_duration_ms"`
	Wait                float64    `json:"upstream_wait_ms"`
	Attempts            []struct {
		SubmittedAt time.Time `json:"submitted_at"`
		ResponseAt  time.Time `json:"response_at"`
		FinishedAt  time.Time `json:"finished_at"`
	} `json:"upstream_attempts"`
}

func requestTiming(t *testing.T, f *fixture) timingLog {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(f.logPath), "stdout.log"))
		if err != nil {
			t.Fatal(err)
		}
		for _, line := range strings.Split(string(data), "\n") {
			var log timingLog
			if json.Unmarshal([]byte(line), &log) == nil && log.Event == "request" {
				return log
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("guard did not finish the request")
	return timingLog{}
}

func TestGuardCancelledStreamTiming(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		received(r)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("X-CPA-TRACE-ID", cpaTrace(cpaRequestOne))
		fmt.Fprint(w, "data: {\"delta\":\"hello\"}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	monitored(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "POST", f.url+"/v1/responses", strings.NewReader(`{"input":"夜莺计划","stream":true}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer timing-stream-key")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.ReadFull(res.Body, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	live := adminQuery(t, f, "")
	checkTimelineScale(t, live)
	if strings.Contains(live, "发送完成") || strings.Contains(live, "网络错误") || !strings.Contains(live, "回传中") {
		t.Error("live request has a terminal state")
	}
	cancel()
	res.Body.Close()
	log := requestTiming(t, f)
	if log.Outcome != "client_cancelled" || log.ResponseCompletedAt != nil || log.CompletedAt.IsZero() || log.Upstream < 35 || log.Upstream > log.Duration {
		t.Fatal("interrupted HTTP 200 stream marked complete or body time lost", log)
	}
	page := adminQuery(t, f, "")
	checkTimelineScale(t, page)
	check(t, page, "客户端取消", "回传中断", "已脱敏", cpaRow(1, cpaRequestOne), "200")
	if strings.Contains(page, "发送完成") || strings.Contains(page, "处理中") || strings.Contains(page, "普通转发") || strings.Contains(page, "client_cancelled") {
		t.Fatal("cancelled stream is reported as normal or unfinished")
	}
}

func TestGuardWaitingAndCancelledBeforeHeaders(t *testing.T) {
	ready := make(chan struct{})
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		received(r)
		close(ready)
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})
	monitored(t, f)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", f.url+"/v1/models", nil)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if res, err := http.DefaultClient.Do(req); err == nil {
			res.Body.Close()
		}
	}()
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal("request never reached upstream")
	}
	live := adminQuery(t, f, "")
	checkTimelineScale(t, live)
	if !strings.Contains(live, "等待响应头") || strings.Contains(live, "网络错误") || strings.Contains(live, "发送完成") {
		t.Error("pending attempt misreported as failed")
	}
	cancel()
	<-done
	requestTiming(t, f)
	page := adminQuery(t, f, "")
	if !strings.Contains(page, "客户端取消") || strings.Contains(page, "处理中") || strings.Contains(page, "发送完成") || strings.Contains(page, "网络错误") {
		t.Fatal("cancelled request is stuck in progress or marked as network failure")
	}
}

func TestGuardUpstreamTimingExcludesRetryGaps(t *testing.T) {
	var calls atomic.Int32
	f := startGuardAt(t, func(w http.ResponseWriter, r *http.Request) {
		received(r)
		time.Sleep(25 * time.Millisecond)
		if calls.Add(1) == 1 {
			w.WriteHeader(503)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		time.Sleep(50 * time.Millisecond)
		fmt.Fprint(w, `{"ok":true}`)
	}, true, "", "", "INITIAL_BACKOFF_MS=100", "MAX_BACKOFF_MS=100", "BACKOFF_JITTER=0")
	monitored(t, f)
	if n, _ := ask(t, f, "ordinary text", "retry-test-key"); n != 200 {
		t.Fatal(n)
	}
	log := requestTiming(t, f)
	if len(log.Attempts) != 2 || log.Attempts[1].FinishedAt.Sub(log.Attempts[1].ResponseAt) < 45*time.Millisecond || log.Duration-log.Upstream < 95 || log.Upstream < 90 {
		t.Fatal("missing upstream body or retry gap included in upstream time", log)
	}
	var total, wait time.Duration
	for _, a := range log.Attempts {
		total += a.FinishedAt.Sub(a.SubmittedAt)
		wait += a.ResponseAt.Sub(a.SubmittedAt)
	}
	if math.Abs(log.Upstream-total.Seconds()*1000) > 1 || math.Abs(log.Wait-wait.Seconds()*1000) > 1 {
		t.Fatal("aggregates do not match the timestamps", log)
	}
	page := adminQuery(t, f, "")
	checkTimelineScale(t, page)
	check(t, page, "上游耗时", "等待响应头", "重试间隔", "读取响应", "回传耗时", "提交前", "响应头到回传", fmt.Sprintf("%.3f 秒", log.Upstream/1000), fmt.Sprintf("%.3f 秒", log.Wait/1000))
	if strings.Contains(page, " ms") {
		t.Fatal("dashboard still uses milliseconds")
	}
}

func TestGuardInterruptedUpstreamAndMixedMaskStats(t *testing.T) {
	f := start(t, func(w http.ResponseWriter, r *http.Request) {
		received(r)
		w.Header().Set("Content-Length", "200")
		fmt.Fprint(w, "truncated")
	})
	config := settingsOf(t, f)
	config["admin_key_env"] = "PM_E2E_ADMIN"
	config["policy"].(map[string]any)["actions"] = map[string]string{"TERM": "warn"}
	saveSettings(t, f, config)
	req, _ := http.NewRequest("POST", f.url+"/v1/responses", strings.NewReader(fmt.Sprintf(`{"input":"%s %s"}`, term, email)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer test-mixed-key")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if _, err := io.ReadAll(res.Body); err != io.ErrUnexpectedEOF {
		t.Fatal("expected truncated response", err)
	}
	log := requestTiming(t, f)
	if log.Outcome != "response_stream_error" || log.ResponseCompletedAt != nil {
		t.Fatal("truncated stream marked as sent", log)
	}
	page := adminQuery(t, f, "")
	check(t, page, "响应中断", "已脱敏请求</dt><dd>1</dd>", "仅提醒请求</dt><dd>0</dd>")
	if strings.Contains(page, "发送完成") {
		t.Fatal("interrupted transmission marked as sent")
	}
}
