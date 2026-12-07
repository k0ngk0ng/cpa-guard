package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/k0ngk0ng/cpa-guard/internal/mask"
	"github.com/k0ngk0ng/cpa-guard/internal/mask/guard"
)

const defaultMaskConfigFile = "mask.json"

func loadMaskConfig() (*mask.Service, error) {
	raw := strings.TrimSpace(os.Getenv("MASK_ENABLED"))
	if raw == "" {
		return nil, nil
	}
	enabled, err := strconv.ParseBool(raw)
	if err != nil {
		return nil, fmt.Errorf("MASK_ENABLED must be true or false")
	}
	if !enabled {
		return nil, nil
	}

	path := strings.TrimSpace(os.Getenv("MASK_CONFIG_FILE"))
	if path == "" {
		path = defaultMaskConfigFile
		if _, err := os.Lstat(path); err != nil {
			return nil, fmt.Errorf("unable to inspect default mask.json")
		}
	}
	service, err := mask.Load(path)
	if err != nil {
		return nil, fmt.Errorf("invalid MASK_CONFIG_FILE: %w", err)
	}
	return service, nil
}

func spoolMaskBody(r *http.Request, cfg Config) (*spooledBody, error) {
	if r.Body == nil || r.ContentLength == 0 {
		return nil, nil
	}
	limit := min(cfg.MaxBodyBytes, int64(mask.MaxBodyBytes))
	if r.ContentLength > limit {
		return nil, &httpError{Status: http.StatusRequestEntityTooLarge, Message: "masking request body exceeds configured limit"}
	}
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("read masking request body: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, &httpError{Status: http.StatusRequestEntityTooLarge, Message: "masking request body exceeds configured limit"}
	}
	return &spooledBody{data: data, size: int64(len(data))}, nil
}

func (p *Proxy) prepareMask(w http.ResponseWriter, r *http.Request, body *spooledBody) (*spooledBody, *mask.Exchange, int) {
	request := r.Clone(r.Context())
	request.Body = http.NoBody
	if body != nil {
		request.Body = io.NopCloser(bytes.NewReader(body.data))
		if body.path != "" {
			file, err := os.Open(body.path)
			if err != nil {
				sendJSONError(w, 500, "unable to inspect request body", 0)
				return nil, nil, 500
			}
			defer file.Close()
			request.Body = file
		}
	}
	data, exchange, status := p.cfg.Mask.Prepare(w, request, p.cfg.MaxBodyBytes)
	if status != 0 || r.Method != http.MethodPost {
		return body, exchange, status
	}
	return &spooledBody{data: data, size: int64(len(data))}, exchange, 0
}

func runMaskCommand() (bool, error) {
	flags := flag.NewFlagSet("cpa-guard", flag.ContinueOnError)
	install := flags.String("install-model", "", "install verified AstrLink Guard files in this directory")
	revision := flags.Bool("model-revision", false, "print the compatible AstrLink Guard revision")
	if err := flags.Parse(os.Args[1:]); err != nil {
		return true, err
	}
	if flags.NArg() != 0 || *revision && *install != "" {
		return true, fmt.Errorf("invalid command arguments")
	}
	if *revision {
		fmt.Println(guard.Revision)
		return true, nil
	}
	if *install != "" {
		if err := guard.Install(context.Background(), *install); err != nil {
			return true, err
		}
		fmt.Printf("AstrLink Guard ready in %s\n", *install)
		return true, nil
	}
	return false, nil
}
