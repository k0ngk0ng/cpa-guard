package gateway

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
)

const eventLimit = 2 << 20
const backlogLimit = 4 << 20

type event struct {
	lines       []string
	data        map[string]any
	waits, size int
}

type pendingText struct {
	frame      *event
	cell       slot
	text, head string
}

type relay struct {
	x     *pass
	w     http.ResponseWriter
	queue []*event
	size  int
	tails map[string]pendingText
	forms []string
}

func relayEvents(w http.ResponseWriter, body io.Reader, x *pass) error {
	s := &relay{x: x, w: w, tails: map[string]pendingText{}}
	for token := range x.byToken {
		core := strings.ToLower(token[2 : len(token)-2])
		s.forms = append(s.forms, "{{"+core+"}}", "{"+core+"}", core)
	}
	sort.Strings(s.forms)
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 4096), eventLimit)
	var lines []string
	size := 0
	for scanner.Scan() {
		line := scanner.Text()
		if line != "" {
			if len(lines) == 0 && strings.HasPrefix(line, ":") {
				if err := s.write(line + "\n\n"); err != nil {
					return err
				}
				continue
			}
			size += len(line) + 1
			if size > eventLimit {
				return limitError
			}
			lines = append(lines, line)
			continue
		}
		if len(lines) > 0 {
			if err := s.handle(lines, size); err != nil {
				return err
			}
			lines = nil
			size = 0
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if len(lines) > 0 {
		if err := s.handle(lines, size); err != nil {
			return err
		}
	}
	s.finish()
	if s.x.restoreErr != nil {
		return s.x.restoreErr
	}
	return s.flush()
}

func (s *relay) write(str string) error {
	if _, err := io.WriteString(s.w, str); err != nil {
		return err
	}
	return http.NewResponseController(s.w).Flush()
}

func (s *relay) finish() {
	for k, t := range s.tails {
		t.cell.set(t.head + s.x.restore(t.text, t.cell.fragment))
		t.frame.waits--
		delete(s.tails, k)
	}
}

func (s *relay) tail(text string) int {
	start := max(0, len(text)-54)
	for i := start; i < len(text); i++ {
		if text[i] != '{' && (!wordByte(text[i]) || i > 0 && (wordByte(text[i-1]) || text[i-1] == '{')) {
			continue
		}
		part := strings.ToLower(text[i:])
		j := sort.SearchStrings(s.forms, part)
		if j < len(s.forms) && len(s.forms[j]) > len(part) && strings.HasPrefix(s.forms[j], part) {
			return i
		}
	}
	return len(text)
}

func (s *relay) handle(lines []string, n int) error {
	s.x.expanded = 0
	var data []string
	name := ""
	for _, l := range lines {
		if v, ok := strings.CutPrefix(l, "data:"); ok {
			data = append(data, strings.TrimPrefix(v, " "))
		}
		if v, ok := strings.CutPrefix(l, "event:"); ok {
			name = strings.TrimSpace(v)
		}
	}
	raw := strings.Join(data, "\n")
	f := &event{lines: lines, size: n}
	if raw == "[DONE]" {
		s.finish()
	} else if raw != "" {
		m, err := object([]byte(raw))
		if err != nil {
			return err
		}
		f.data = m
		typ := textOf(m, "type")
		if typ == "" {
			typ = name
		}
		terminal := in(typ, "message_stop", "response.completed", "response.failed", "response.incomplete")
		if terminal {
			s.finish()
		}
		if in(typ, "ping", "keepalive", "response.in_progress") {
			return s.write(strings.Join(lines, "\n") + "\n\n")
		}
		if terminal || strings.HasSuffix(typ, ".done") {
			err = s.x.transform(m, false, position{})
		} else {
			err = s.restoreDeltas(f, typ)
		}
		if err != nil {
			return err
		}
	}
	if s.x.restoreErr != nil {
		return s.x.restoreErr
	}
	s.queue = append(s.queue, f)
	s.size += n
	if s.size > backlogLimit {
		return limitError
	}
	return s.flush()
}

func (s *relay) restoreDeltas(f *event, typ string) error {
	ctx := typ
	for _, k := range []string{"item_id", "index", "output_index", "content_index", "summary_index"} {
		if v, ok := f.data[k]; ok {
			ctx += fmt.Sprintf("|%s=%v", k, v)
		}
	}
	fields, err := s.x.slots(f.data, position{stream: true}, false)
	if err != nil {
		return err
	}
	for _, cell := range fields {
		if cell.signed {
			continue
		}
		val := cell.value
		if !cell.delta {
			cell.set(s.x.restore(val, false))
			continue
		}
		id := ctx + "|" + cell.path
		if prev, ok := s.tails[id]; ok {
			val = prev.text + val
			prev.frame.waits--
			delete(s.tails, id)
		}
		cut := s.tail(val)
		head := s.x.restore(val[:cut], cell.fragment)
		cell.set(head)
		if cut < len(val) {
			s.tails[id] = pendingText{f, cell, val[cut:], head}
			f.waits++
		}
	}
	return s.x.restoreErr
}

func (s *relay) flush() error {
	for len(s.queue) > 0 && s.queue[0].waits == 0 {
		f := s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		s.size -= f.size
		var b bytes.Buffer
		sent := false
		for _, l := range f.lines {
			if f.data != nil && strings.HasPrefix(l, "data:") {
				if sent {
					continue
				}
				raw, err := json.Marshal(f.data)
				if err != nil {
					return err
				}
				b.WriteString("data: ")
				b.Write(raw)
				sent = true
			} else {
				b.WriteString(l)
			}
			b.WriteByte('\n')
		}
		b.WriteByte('\n')
		if err := s.write(b.String()); err != nil {
			return err
		}
	}
	return nil
}
