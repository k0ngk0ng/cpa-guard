package mask

import (
	"bytes"
	"encoding/json"
	"net/http"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/redact"
)

type messageOutput struct {
	header http.Header
	data   bytes.Buffer
}

func (output *messageOutput) Header() http.Header { return output.header }
func (output *messageOutput) WriteHeader(int)     {}
func (output *messageOutput) Flush()              {}
func (output *messageOutput) Write(data []byte) (int, error) {
	return output.data.Write(data)
}

type MessageRestorer struct {
	exchange *Exchange
	output   *messageOutput
	writer   *redact.ScopedWriter
}

func (exchange *Exchange) NewMessageRestorer() *MessageRestorer {
	output := &messageOutput{header: http.Header{"Content-Type": {"text/event-stream"}}}
	return &MessageRestorer{exchange: exchange, output: output, writer: exchange.engine.NewWriter(output)}
}

func (restorer *MessageRestorer) take() [][]byte {
	if restorer.writer.Restored() {
		restorer.exchange.record.restored()
	}
	var messages [][]byte
	for {
		data := restorer.output.data.Bytes()
		at := bytes.Index(data, []byte("\n\n"))
		if at < 0 {
			break
		}
		frame := bytes.TrimPrefix(data[:at], []byte("data: "))
		messages = append(messages, bytes.Clone(frame))
		restorer.output.data.Next(at + 2)
	}
	return messages
}

func (restorer *MessageRestorer) Restore(data []byte) ([][]byte, error) {
	var compact bytes.Buffer
	if len(data) > eventLimit || json.Compact(&compact, data) != nil {
		messages, err := restorer.Finish()
		restorer.writer = restorer.exchange.engine.NewWriter(restorer.output)
		return append(messages, data), err
	}
	frame := append([]byte("data: "), compact.Bytes()...)
	frame = append(frame, '\n', '\n')
	if _, err := restorer.writer.Write(frame); err != nil {
		return nil, err
	}
	return restorer.take(), nil
}

func (restorer *MessageRestorer) Finish() ([][]byte, error) {
	err := restorer.writer.Finish()
	return restorer.take(), err
}
