package mask

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/redact"
)

const eventLimit = 2 << 20

func relayEvents(w http.ResponseWriter, body io.Reader, engine *redact.Engine, record *RequestRecord) error {
	writer := engine.NewWriter(w)
	reader := bufio.NewReaderSize(body, 64<<10)
	var event bytes.Buffer
	for {
		line, err := reader.ReadSlice('\n')
		event.Write(line)
		if event.Len() > eventLimit {
			if err := writer.Bypass(); err != nil {
				return err
			}
			if _, err := (responseFlusher{w}).Write(event.Bytes()); err != nil {
				return err
			}
			_, err := io.Copy(responseFlusher{w}, reader)
			return err
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		blank := bytes.Equal(line, []byte("\n")) || bytes.Equal(line, []byte("\r\n"))
		comment := len(line) > 0 && line[0] == ':' && event.Len() == len(line)
		if blank || comment || err != nil {
			if _, writeErr := writer.Write(event.Bytes()); writeErr != nil {
				return writeErr
			}
			if writer.Restored() {
				record.restored()
			}
			event.Reset()
			writer.Flush()
		}
		if err != nil {
			if finishErr := writer.Finish(); finishErr != nil {
				return finishErr
			}
			if writer.Restored() {
				record.restored()
			}
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}
