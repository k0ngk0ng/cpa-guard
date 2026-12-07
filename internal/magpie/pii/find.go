package pii

import (
	"container/list"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/redact"
)

type backend struct {
	turn     chan struct{}
	waiting  *atomic.Int32
	cache    *lru
	disk     *diskState
	path     func() string
	classify func([]string) ([][]redact.Found, error)
	heldBack func() error

	chunk int

	sent sentSet

	queue queue

	reading readingSet
}

func (b *backend) size() int {
	if b.chunk > 0 {
		return b.chunk
	}
	return chunkSize
}

func Bounded(ctx context.Context) context.Context { return context.WithValue(ctx, boundedKey{}, true) }

type boundedKey struct{}

func IsBounded(ctx context.Context) bool { v, _ := ctx.Value(boundedKey{}).(bool); return v }

const backlogCap = guardChunk

type sentSet struct {
	mu        sync.Mutex
	cur, prev map[[32]byte]bool
}

const sentMax = 50000

func (s *sentSet) mark(ks [][32]byte) map[[32]byte]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := map[[32]byte]bool{}
	for _, k := range ks {
		if s.cur[k] || s.prev[k] {
			was[k] = true
		}
	}
	for _, k := range ks {
		if s.cur == nil || len(s.cur) >= sentMax {
			s.prev, s.cur = s.cur, map[[32]byte]bool{}
		}
		s.cur[k] = true
	}
	return was
}

func (b *backend) find(ctx context.Context, texts []string) ([][]redact.Found, error) {
	b.loadCache()
	out, miss := b.known(texts, nil)
	if len(miss) == 0 {
		return out, nil
	}

	lenient := IsBounded(ctx)
	var ks [][32]byte
	for _, u := range b.missing(texts, miss, nil) {
		ks = append(ks, sha256.Sum256([]byte(u)))
	}
	backlog := b.sent.mark(ks)

	until, early := ctx.Deadline()
	early = early && !lenient
	answered := false

	left := func(got map[[32]byte][]redact.Found, miss []int, read int) int {
		n, old := 0, 0
		for _, u := range b.missing(texts, miss, got) {
			if backlog[sha256.Sum256([]byte(u))] {
				old += len(u)
			} else {
				n += len(u)
			}
		}
		switch {
		case lenient:
			return n + min(old, max(0, backlogCap-read))
		case early && !answered:

			return n
		}
		return n + old
	}
	if ctx.Err() != nil {
		return b.partial(ctx, texts)
	}
	if err := b.heldBack(); err != nil {
		return nil, err
	}
	if !b.takeTurn(ctx, left(nil, miss, 0)) {
		return b.partial(ctx, texts)
	}
	type result struct {
		out [][]redact.Found
		err error
	}
	done := make(chan result, 1)
	go func() {
		held := true
		defer func() {
			if held {
				<-b.turn
			}
		}()

		answer := func(r result) {
			if !answered {
				answered = true
				done <- r
			}
		}
		rctx := ctx
		after, stop := context.WithDeadline(context.WithoutCancel(ctx), until)
		defer stop()

		got := map[[32]byte][]redact.Found{}

		out, miss := b.known(texts, got)
		read := 0
		for c := 0; len(miss) > 0; c++ {
			if c > 0 {

				if rctx.Err() != nil {
					answer(result{nil, errWaitEnded})
					return
				}

				n := left(got, miss, read)
				<-b.turn
				held = false
				if !b.takeTurn(rctx, n) {
					answer(result{nil, errWaitEnded})
					return
				}
				held = true
			}

			if err := b.heldBack(); err != nil {
				answer(result{nil, err})
				return
			}
			units := b.missing(texts, miss, got)
			if early && !answered && !slices.ContainsFunc(units, func(u string) bool { return !backlog[sha256.Sum256([]byte(u))] }) {
				answer(result{slices.Clone(out), &Partial{Missing: len(miss), Of: len(texts), Err: afterSent}})
				rctx = after
			}
			if lenient {

				var keep []string
				for _, u := range units {
					if !backlog[sha256.Sum256([]byte(u))] || read < backlogCap {
						keep = append(keep, u)
					}
				}
				if len(keep) == 0 {
					break
				}
				units = keep
			}
			chunks, parts, wait, release := b.reading.claim(units, b.size())
			if len(chunks) == 0 && wait != nil {

				select {
				case <-wait:
				case <-rctx.Done():
					answer(result{nil, errWaitEnded})
					return
				}
				miss = b.still(texts, miss, got, out)
				continue
			}
			if len(chunks) == 0 {
				answer(result{nil, fmt.Errorf("the local masking model has no text to read for %d texts", len(miss))})
				return
			}
			found, err := classifySafely(b.classify, chunks[:1])
			if err != nil {
				release()
				answer(result{nil, err})
				return
			}
			b.cache.mu.Lock()
			for _, p := range parts[0] {
				k := sha256.Sum256([]byte(p.s))
				if backlog[k] {
					read += len(p.s)
				}
				got[k] = spread(p.s, within(found[0], p.at, p.at+len(p.s)))
				b.cache.put(k, got[k])
			}
			b.cache.mu.Unlock()
			release()
			b.saveSoon()
			miss = b.still(texts, miss, got, out)
		}
		answer(result{out, nil})
	}()
	select {
	case r := <-done:
		if r.err == errWaitEnded {
			return b.partial(ctx, texts)
		}
		return r.out, r.err
	case <-ctx.Done():
		return b.partial(ctx, texts)
	}
}

func classifySafely(classify func([]string) ([][]redact.Found, error), texts []string) (out [][]redact.Found, err error) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("pii: the local model panicked reading a request: %v\n%s", r, debug.Stack())
			out, err = nil, fmt.Errorf("the local masking model failed reading this request (%v)", r)
		}
	}()
	return classify(texts)
}

func (b *backend) still(texts []string, miss []int, got map[[32]byte][]redact.Found, out [][]redact.Found) []int {
	sub := make([]string, len(miss))
	for j, i := range miss {
		sub[j] = texts[i]
	}
	o, m := b.known(sub, got)
	for j, i := range miss {
		out[i] = o[j]
	}
	var left []int
	for _, j := range m {
		left = append(left, miss[j])
	}
	return left
}

type readingSet struct {
	mu sync.Mutex
	m  map[[32]byte]chan struct{}
}

func (r *readingSet) claim(units []string, size int) (chunks []string, parts [][]part, wait <-chan struct{}, release func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var rest []string
	for _, u := range units {
		if c, ok := r.m[sha256.Sum256([]byte(u))]; ok {
			if wait == nil {
				wait = c
			}
			continue
		}
		rest = append(rest, u)
	}
	chunks, parts = joinAt(rest, size)
	if len(chunks) == 0 {
		return nil, nil, wait, func() {}
	}
	if r.m == nil {
		r.m = map[[32]byte]chan struct{}{}
	}
	c := make(chan struct{})
	var ks [][32]byte
	for _, p := range parts[0] {
		k := sha256.Sum256([]byte(p.s))
		if _, ok := r.m[k]; !ok {
			r.m[k] = c
			ks = append(ks, k)
		}
	}
	return chunks, parts, wait, func() {
		r.mu.Lock()
		for _, k := range ks {
			delete(r.m, k)
		}
		r.mu.Unlock()
		close(c)
	}
}

var errWaitEnded = errors.New("the wait ended")

var afterSent = errors.New("what is left was sent before without the model's reading, and is read after the request")

type Partial struct {
	Missing, Of int
	Err         error
}

func (p *Partial) Error() string {
	return fmt.Sprintf("the local masking model read %d of %d texts in time: %v", p.Of-p.Missing, p.Of, p.Err)
}

func (p *Partial) Unwrap() error { return p.Err }

func (b *backend) partial(ctx context.Context, texts []string) ([][]redact.Found, error) {
	out, miss := b.known(texts, nil)
	return out, &Partial{Missing: len(miss), Of: len(texts), Err: waitErr(ctx)}
}

func (b *backend) takeTurn(ctx context.Context, left int) bool {
	b.waiting.Add(1)
	defer b.waiting.Add(-1)
	w := b.queue.add(left)
	defer b.queue.remove(w)
	for {
		next, changed := b.queue.next(w)
		if !next {
			select {
			case <-changed:
				continue
			case <-ctx.Done():
				return false
			}
		}
		select {
		case b.turn <- struct{}{}:
			return true
		case <-changed:
		case <-ctx.Done():
			return false
		}
	}
}

type queue struct {
	mu      sync.Mutex
	seq     uint64
	waiters map[*waiter]bool

	changed chan struct{}
}

type waiter struct {
	left int
	seq  uint64
}

func (q *queue) add(left int) *waiter {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.seq++
	w := &waiter{left, q.seq}
	if q.waiters == nil {
		q.waiters = map[*waiter]bool{}
	}
	q.waiters[w] = true
	q.changedLocked()
	return w
}

func (q *queue) remove(w *waiter) {
	q.mu.Lock()
	defer q.mu.Unlock()
	delete(q.waiters, w)
	q.changedLocked()
}

func (q *queue) changedLocked() {
	if q.changed != nil {
		close(q.changed)
	}
	q.changed = make(chan struct{})
}

func (q *queue) next(w *waiter) (bool, <-chan struct{}) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for o := range q.waiters {
		if o.left < w.left || o.left == w.left && o.seq < w.seq {
			return false, q.changed
		}
	}
	return true, q.changed
}

func waitErr(ctx context.Context) error {
	return fmt.Errorf("stopped waiting for the local masking model: %w", context.Cause(ctx))
}

func (b *backend) known(texts []string, got map[[32]byte][]redact.Found) (out [][]redact.Found, miss []int) {
	out = make([][]redact.Found, len(texts))
	b.cache.mu.Lock()
	defer b.cache.mu.Unlock()
	look := func(s string) ([]redact.Found, bool) {
		k := sha256.Sum256([]byte(s))
		if fs, ok := got[k]; ok {
			return fs, true
		}
		if fs, ok := b.cache.get(k); ok && fits(fs, s) {
			return fs, true
		}
		return nil, false
	}
	for i, t := range texts {
		if fs, ok := look(t); ok {
			out[i] = fs
			continue
		}
		ps := cut(t, b.size())
		if len(ps) < 2 {
			miss = append(miss, i)
			continue
		}
		var all []redact.Found
		ok := true
		for _, p := range ps {
			fs, have := look(t[p.at:p.end])
			if !have {
				ok = false
				break
			}
			for _, f := range fs {
				all = append(all, redact.Found{Start: f.Start + p.at, End: f.End + p.at, Label: f.Label, Score: f.Score})
			}
		}
		if !ok {
			miss = append(miss, i)
			continue
		}
		out[i] = spread(t, merge(all))
		b.cache.put(sha256.Sum256([]byte(t)), out[i])
	}
	return out, miss
}

func fits(fs []redact.Found, t string) bool {
	for _, f := range fs {
		if f.Start < 0 || f.End > len(t) || f.Start >= f.End {
			return false
		}
	}
	return true
}

const chunkSize = 12 << 10

const guardChunk = 4 << 10

const (
	pieceSize    = chunkSize
	pieceOverlap = 1 << 10
)

type span struct{ at, end int }

func pieces(t string) []span { return cut(t, pieceSize) }

func cut(t string, size int) []span {
	if t == "" {
		return nil
	}
	if len(t) <= size {
		return []span{{0, len(t)}}
	}
	var out []span
	for at := 0; ; {
		end := at + size
		if end >= len(t) {
			return append(out, span{at, len(t)})
		}
		half := at + size/2
		if i := landmark(t, half, end, '\n'); i >= 0 {
			end = i
		} else if i := landmark(t, half, end, ' '); i >= 0 {
			end = i
		} else {
			for end > half && !utf8.RuneStart(t[end]) {
				end--
			}
		}
		out = append(out, span{at, end})
		next := end - pieceOverlap
		if i := strings.IndexByte(t[next:end-pieceOverlap/2], '\n'); i >= 0 {
			next += i + 1
		} else if i := strings.IndexByte(t[next:end-pieceOverlap/2], ' '); i >= 0 {
			next += i + 1
		} else {

			for next < end && !utf8.RuneStart(t[next]) {
				next++
			}
		}
		at = next
	}
}

func landmark(t string, from, to int, c byte) int {
	best, at := uint64(0), -1
	for i := from; i < to; i++ {
		if t[i] != c {
			continue
		}
		e := i + 1
		h := uint64(14695981039346656037)
		for _, b := range []byte(t[max(0, e-landmarkLen):e]) {
			h ^= uint64(b)
			h *= 1099511628211
		}
		if at < 0 || h < best {
			best, at = h, e
		}
	}
	return at
}

const landmarkLen = 48

func spread(t string, fs []redact.Found) []redact.Found {
	type find struct {
		label string
		score float64
	}
	best := map[string]find{}
	for _, f := range fs {
		v := t[f.Start:f.End]
		if len(v) < minSpread {
			continue
		}
		if b, ok := best[v]; !ok || f.Score > b.score {
			best[v] = find{f.Label, f.Score}
		}
	}
	if len(best) == 0 {
		return fs
	}
	out := slices.Clone(fs)
	more := false
	for v, b := range best {
		for at := 0; ; {
			i := strings.Index(t[at:], v)
			if i < 0 {
				break
			}
			out = append(out, redact.Found{Start: at + i, End: at + i + len(v), Label: b.label, Score: b.score})
			more = true
			at += i + len(v)
		}
	}
	if !more {
		return fs
	}
	return merge(out)
}

const minSpread = 8

func merge(fs []redact.Found) []redact.Found {
	sort.Slice(fs, func(i, j int) bool {
		if fs[i].Start != fs[j].Start {
			return fs[i].Start < fs[j].Start
		}
		return fs[i].End > fs[j].End
	})
	var out []redact.Found
	for _, f := range fs {
		if n := len(out); n > 0 {
			last := &out[n-1]
			if f.Start < last.End || f.Start == last.End && f.Label == last.Label {
				if f.End-f.Start > last.End-last.Start {
					last.Label = f.Label
				}
				last.End = max(last.End, f.End)

				last.Score = max(last.Score, f.Score)
				continue
			}
		}
		out = append(out, f)
	}
	return out
}

func (b *backend) missing(texts []string, miss []int, got map[[32]byte][]redact.Found) []string {
	var out []string
	seen := map[[32]byte]bool{}
	b.cache.mu.Lock()
	defer b.cache.mu.Unlock()
	for j := len(miss) - 1; j >= 0; j-- {
		t := texts[miss[j]]
		ps := cut(t, b.size())
		for q := len(ps) - 1; q >= 0; q-- {
			p := ps[q]
			s := t[p.at:p.end]
			k := sha256.Sum256([]byte(s))
			if seen[k] {
				continue
			}
			seen[k] = true
			if _, ok := got[k]; ok {
				continue
			}
			if fs, ok := b.cache.get(k); ok && fits(fs, s) {
				continue
			}
			out = append(out, s)
		}
		if t == "" {

			k := sha256.Sum256(nil)
			if !seen[k] {
				seen[k] = true
				out = append(out, "")
			}
		}
	}
	return out
}

const sep = "\n\n"

type part struct {
	s  string
	at int
}

func join(texts []string) (chunks []string, parts [][]part) { return joinAt(texts, chunkSize) }

func joinAt(texts []string, size int) (chunks []string, parts [][]part) {
	cur, curParts := "", []part(nil)
	flush := func() {
		if curParts != nil {
			chunks, parts = append(chunks, cur), append(parts, curParts)
			cur, curParts = "", nil
		}
	}
	for _, t := range texts {
		if curParts != nil && len(cur)+len(sep)+len(t) > size {
			flush()
		}
		if curParts != nil {
			cur += sep
		}
		curParts = append(curParts, part{t, len(cur)})
		cur += t
	}
	flush()
	return chunks, parts
}

func within(fs []redact.Found, a, b int) []redact.Found {
	var out []redact.Found
	for _, f := range fs {
		s, e := max(f.Start, a), min(f.End, b)
		if s < e {
			out = append(out, redact.Found{Start: s - a, End: e - a, Label: f.Label, Score: f.Score})
		}
	}
	return out
}

var cache = newLRU(20000)

type lru struct {
	mu  sync.Mutex
	max int
	ll  *list.List
	m   map[[32]byte]*list.Element
}

type entry struct {
	k  [32]byte
	fs []redact.Found
}

func newLRU(n int) *lru { return &lru{max: n, ll: list.New(), m: map[[32]byte]*list.Element{}} }

func (c *lru) get(k [32]byte) ([]redact.Found, bool) {
	e, ok := c.m[k]
	if !ok {
		return nil, false
	}
	c.ll.MoveToFront(e)
	return e.Value.(*entry).fs, true
}

func (c *lru) put(k [32]byte, fs []redact.Found) {
	if e, ok := c.m[k]; ok {
		c.ll.MoveToFront(e)
		e.Value.(*entry).fs = fs
		return
	}
	c.m[k] = c.ll.PushFront(&entry{k, fs})
	for c.ll.Len() > c.max {
		e := c.ll.Back()
		c.ll.Remove(e)
		delete(c.m, e.Value.(*entry).k)
	}
}
