package guard

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/k0ngk0ng/cpa-guard/internal/mask/guard/coreml"
)

var labels = []string{"O",
	"B-email", "I-email", "B-phone", "I-phone", "B-account", "I-account",
	"B-payment_card", "I-payment_card", "B-ip_address", "I-ip_address",
	"B-url", "I-url", "B-common_secret", "I-common_secret",
	"B-private_address", "I-private_address", "B-private_date", "I-private_date",
	"B-private_person", "I-private_person"}

var Files = []string{"model_int8.onnx", "model_int8.onnx_data", "tokenizer.json"}

type Model struct {
	tok *tokenizer
	net *net
	ml  *coreml.Model

	MLErr error

	mlFail atomic.Pointer[string]
}

func (m *Model) Backend() (via, device string, err error) {
	if m.ml == nil {
		if !coreml.Available {
			return "", "CPU", nil
		}
		return "", "CPU", m.MLErr
	}
	if e := m.mlFail.Load(); e != nil {
		return "", "CPU", errors.New(*e)
	}
	return "CoreML", m.ml.Device, nil
}

type Span struct {
	Start, End int
	Label      string
	Score      float64
}

const MinScore = 0.8

const Floor = 0.5

const (
	window  = maxPos - 2
	overlap = 128
)

func Load(dir string) (*Model, error) {
	tok, err := loadTokenizer(filepath.Join(dir, "tokenizer.json"), vocabSize)
	if err != nil {
		return nil, fmt.Errorf("tokenizer: %w", err)
	}
	nt, err := loadNet(filepath.Join(dir, "model_int8.onnx"))
	if err != nil {
		return nil, fmt.Errorf("model: %w", err)
	}
	if nt.labels != len(labels) {
		return nil, fmt.Errorf("model: %d labels, not %d", nt.labels, len(labels))
	}
	m := &Model{tok: tok, net: nt}
	m.ml, m.MLErr = openCoreML(dir, nt)
	return m, nil
}

func (m *Model) logits(ids []int, procs int) []float32 {
	if m.ml != nil && len(ids) >= coremlMin {
		lg, err := coremlRead(m.ml, m.net, ids)
		if err == nil {
			m.mlFail.Store(nil)
			return lg
		}
		e := err.Error()
		m.mlFail.Store(&e)
	}
	if procs == 0 {
		procs = take(Cores())
		defer give(procs)
	}
	return m.net.logits(ids, procs)
}

func Cores() int { return max(1, min(4, runtime.GOMAXPROCS(0)/2)) }

var cores = make(chan struct{}, Cores())

func take(want int) int {
	cores <- struct{}{}
	n := 1
	for n < want {
		select {
		case cores <- struct{}{}:
			n++
		default:
			return n
		}
	}
	return n
}

func give(n int) {
	for range n {
		<-cores
	}
}

func (m *Model) FindText(text string) []Span {
	toks := m.tok.encode(text)
	n := len(toks)
	if n == 0 {
		return nil
	}
	var starts []int
	for start := 0; ; start = start + window - overlap {
		starts = append(starts, start)
		if start+window >= n {
			break
		}
	}
	lgs := make([][]float32, len(starts))
	ids := func(w int) []int {
		start := starts[w]
		end := min(start+window, n)
		ids := make([]int, 0, end-start+2)
		ids = append(ids, 0)
		for _, t := range toks[start:end] {
			ids = append(ids, t.id)
		}
		return append(ids, 2)
	}
	if m.ml != nil {
		for w := range starts {
			lgs[w] = m.logits(ids(w), 0)
		}
	} else {
		at := min(Cores(), len(starts))
		var next atomic.Int32
		var wg sync.WaitGroup
		var c carried
		for range at {
			wg.Go(func() {
				defer c.catch()
				for w := int(next.Add(1)) - 1; w < len(starts); w = int(next.Add(1)) - 1 {
					func() {
						procs := take(max(1, Cores()/at))
						defer give(procs)
						lgs[w] = m.net.logits(ids(w), procs)
					}()
				}
			})
		}
		wg.Wait()
		c.rethrow()
	}
	lab := make([]int, n)
	prob := make([]float64, n)
	margin := make([]int, n)
	for i := range margin {
		margin[i] = -1
	}
	k := len(labels)
	for w, start := range starts {
		end := min(start+window, n)
		lg := lgs[w]
		for i := 0; i < end-start; i++ {
			j := start + i
			mg := min(i, end-start-1-i)
			if mg <= margin[j] {
				continue
			}
			row := lg[(i+1)*k : (i+2)*k]
			best, mx := 0, row[0]
			for c, v := range row {
				if v > mx {
					best, mx = c, v
				}
			}
			var sum float64
			for _, v := range row {
				sum += math.Exp(float64(v - mx))
			}
			margin[j], lab[j], prob[j] = mg, best, 1/sum
		}
	}
	return decode(toks, lab, prob)
}

type carried struct{ p atomic.Pointer[any] }

func (c *carried) catch() {
	if r := recover(); r != nil {
		c.p.CompareAndSwap(nil, &r)
	}
}

func (c *carried) rethrow() {
	if p := c.p.Load(); p != nil {
		panic(*p)
	}
}

func decode(toks []token, lab []int, prob []float64) []Span {
	var spans []Span
	cur := -1
	for j, t := range toks {
		if t.start == t.end {
			continue
		}
		tag := labels[lab[j]]
		if tag == "O" {
			cur = -1
			continue
		}
		kind := tag[2:]
		if tag[0] == 'B' || cur < 0 || spans[cur].Label != kind {
			spans = append(spans, Span{t.start, t.end, kind, prob[j]})
			cur = len(spans) - 1
			continue
		}
		spans[cur].End = t.end
		spans[cur].Score = min(spans[cur].Score, prob[j])
	}
	out := spans[:0]
	for _, s := range spans {
		if s.Score >= Floor {
			out = append(out, s)
		}
	}
	return out
}
