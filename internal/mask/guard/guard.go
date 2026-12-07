package guard

import (
	"context"
	"fmt"
	"math"
	"runtime"
	"sync/atomic"
)

var labels = []string{"O",
	"B-email", "I-email", "B-phone", "I-phone", "B-account", "I-account",
	"B-payment_card", "I-payment_card", "B-ip_address", "I-ip_address",
	"B-url", "I-url", "B-common_secret", "I-common_secret",
	"B-private_address", "I-private_address", "B-private_date", "I-private_date",
	"B-private_person", "I-private_person"}

type Model struct {
	tok *tokenizer
	net *net
}

type Span struct {
	Start, End int
	Label      string
	Score      float64
}

const Floor = 0.5

const (
	window  = maxPos - 2
	overlap = 128
)

func load(graph, weights, vocab []byte) (*Model, error) {
	tok, err := loadTokenizer(vocab, vocabSize)
	if err != nil {
		return nil, err
	}
	nt, err := loadNet(graph, weights)
	if err != nil {
		return nil, err
	}
	if nt.labels != len(labels) {
		return nil, fmt.Errorf("invalid classifier output count %d", nt.labels)
	}
	return &Model{tok, nt}, nil
}

func (m *Model) Find(ctx context.Context, text string) ([]Span, error) {
	toks := m.tok.encode(text)
	n := len(toks)
	if n == 0 {
		return nil, nil
	}
	procs := max(1, min(4, runtime.GOMAXPROCS(0)/2))
	lab := make([]int, n)
	prob := make([]float64, n)
	margin := make([]int, n)
	for i := range margin {
		margin[i] = -1
	}
	k := len(labels)
	for start := 0; ; start += window - overlap {
		end := min(start+window, n)
		ids := make([]int, 1, end-start+2)
		for _, t := range toks[start:end] {
			ids = append(ids, t.id)
		}
		ids = append(ids, 2)
		lg, err := m.net.logits(ctx, ids, procs)
		if err != nil {
			return nil, err
		}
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
		if end == n {
			break
		}
	}
	return decode(toks, lab, prob), nil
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
