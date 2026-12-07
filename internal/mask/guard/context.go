package guard

import "context"

func (m *Model) Find(ctx context.Context, text string) ([]Span, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	spans := m.FindText(text)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return spans, nil
}
