package mask

import (
	"bufio"
	"io"
	"net/http"

	"github.com/k0ngk0ng/cpa-guard/internal/magpie/redact"
)

const eventLimit = 2 << 20

func relayEvents(w http.ResponseWriter, body io.Reader, engine *redact.Engine) error {
	writer := engine.NewWriter(w)
	s := bufio.NewScanner(body)
	s.Buffer(make([]byte, 4096), eventLimit)
	size := 0
	for s.Scan() {
		line := s.Text()
		size += len(line) + 1
		if size > eventLimit {
			return limitError
		}
		if _, err := io.WriteString(writer, line+"\n"); err != nil {
			return err
		}
		if line == "" {
			size = 0
			writer.Flush()
		}
	}
	if err := s.Err(); err != nil {
		return err
	}
	return writer.Finish()
}
