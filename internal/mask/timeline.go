package mask

import (
	"slices"
	"time"
)

type timelineStep struct {
	Label, Note, Value string
	Time               time.Time
	From, At           float64
	Current, Stopped   bool
}

func (e auditEntry) maskResult() string {
	switch e.Bypass {
	case "processing_limit":
		return "超出处理上限"
	case "processing_failure":
		return "处理失败"
	case "":
		if e.Masked {
			return "已替换"
		}
		if e.Warned {
			return "仅提醒"
		}
		return "未命中"
	default:
		return "格式不支持"
	}
}

func (e auditEntry) timelineEnd() timelineStep {
	step := timelineStep{Time: e.Time.Add(e.Duration), Label: e.description(), Current: !e.Completed, Stopped: e.Interrupted()}
	if e.WebSocket {
		switch {
		case step.Current:
			step.Label = "当前"
		case step.Stopped:
			step.Label = "连接中断"
		default:
			step.Label = "连接已关闭"
		}
	} else if !e.ReturnedAt.IsZero() {
		step.Note, step.Value = "回传耗时", seconds(e.ReturnDuration)
		if step.Stopped {
			step.Label = "回传中断"
		} else if e.Completed {
			step.Label = "发送完成"
		}
	} else if step.Current && len(e.Attempts) > 0 && e.UpstreamResponseAt.IsZero() {
		step.Note, step.Value = "累计等待", seconds(e.HeaderWait)
	}
	return step
}

func (e auditEntry) Timeline() []timelineStep {
	steps := make([]timelineStep, 0, 8)
	add := func(at time.Time, label, note, value string) {
		if !at.IsZero() {
			steps = append(steps, timelineStep{Time: at, Label: label, Note: note, Value: value})
		}
	}
	add(e.Time, "收到用户请求", "", "")
	add(e.MaskStartedAt, "开始脱敏", "", "")
	if e.MaskProcessed {
		label := "脱敏完成"
		if e.Bypass != "" {
			label = "脱敏透传"
		}
		add(e.MaskFinishedAt, label, e.maskResult(), "")
	}
	if len(e.Attempts) > 0 {
		add(e.SubmittedAt, "首次提交上游", "提交前", interval(e.Time, e.SubmittedAt))
		note := "等待响应头"
		if len(e.Attempts) > 1 {
			note = "含重试"
		}
		add(e.UpstreamResponseAt, "收到上游响应头", note, interval(e.SubmittedAt, e.UpstreamResponseAt))
	}
	if e.WebSocket {
		add(e.ReturnedAt, "WebSocket 已连接", "", "")
		add(e.LastWebSocketEventAt, "最近事件", e.LastWebSocketEvent, "")
	} else if !e.UpstreamResponseAt.IsZero() {
		add(e.ReturnedAt, "开始回传", "响应头到回传", interval(e.UpstreamResponseAt, e.ReturnedAt))
	} else {
		add(e.ReturnedAt, "开始回传", "", "")
	}
	steps = append(steps, e.timelineEnd())
	slices.SortStableFunc(steps, func(a, b timelineStep) int { return a.Time.Compare(b.Time) })
	if e.Duration > 0 {
		var previous float64
		for i := range steps {
			steps[i].From = previous
			steps[i].At = 100 * float64(steps[i].Time.Sub(e.Time)) / float64(e.Duration)
			previous = steps[i].At
		}
	}
	return steps
}
