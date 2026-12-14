package mask

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"io"
	"net/http"
	"slices"
)

//go:embed dashboard.js
var dashboardScript []byte

type feedRequest struct {
	Filter   string `json:"filter"`
	Page     int    `json:"page"`
	PageSize int    `json:"pageSize"`
	Focus    string `json:"focus"`
}

type feedResponse struct {
	RowsHTML     string `json:"rowsHtml"`
	StatsHTML    string `json:"statsHtml"`
	FocusHTML    string `json:"focusHtml"`
	FocusExpired bool   `json:"focusExpired"`
	Total        int    `json:"total"`
	Page         int    `json:"page"`
	Pages        int    `json:"pages"`
}

func (g *processor) dashboardData(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var request feedRequest
	if decoder.Decode(&request) != nil || decoder.Decode(new(any)) != io.EOF {
		http.Error(w, "invalid feed request", http.StatusBadRequest)
		return
	}
	if request.Filter != "masked" && request.Filter != "plain" {
		request.Filter = "all"
	}
	if request.PageSize < 1 || request.PageSize > 200 {
		request.PageSize = 100
	}
	view := g.audit.view("", request.Page, request.PageSize, request.Filter)
	var rows, stats, focus bytes.Buffer
	if dashboardPage.ExecuteTemplate(&rows, "guard-rows", view) != nil || dashboardPage.ExecuteTemplate(&stats, "guard-stats", view) != nil {
		http.Error(w, "unable to render request data", http.StatusInternalServerError)
		return
	}
	response := feedResponse{RowsHTML: rows.String(), StatsHTML: stats.String(), Total: view.Total, Page: view.Page, Pages: view.Pages}
	if request.Focus != "" {
		matches := func(entry auditEntry) bool { return entry.RequestID == request.Focus }
		index := slices.IndexFunc(view.Rows, matches)
		if index < 0 {
			view = g.audit.view("", 1, journalSize, "all")
			index = slices.IndexFunc(view.Rows, matches)
		}
		response.FocusExpired = index < 0
		if !response.FocusExpired {
			view.Rows = view.Rows[index : index+1]
			if dashboardPage.ExecuteTemplate(&focus, "guard-rows", view) != nil {
				http.Error(w, "unable to render request detail", http.StatusInternalServerError)
				return
			}
			response.FocusHTML = focus.String()
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(response)
}
