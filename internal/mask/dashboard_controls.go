package mask

import (
	"fmt"
	"net/url"
	"strconv"
	"time"
)

type dashboardSettings struct {
	page, pageSize, refresh int
	filter                  string
}

func dashboardNumber(values url.Values, name string, fallback, minValue, maxValue int) int {
	n, err := strconv.Atoi(values.Get(name))
	if err != nil || n < minValue || n > maxValue {
		return fallback
	}
	return n
}

func dashboardOptions(values url.Values) dashboardSettings {
	settings := dashboardSettings{
		page:     dashboardNumber(values, "page", 1, 1, 1<<30),
		pageSize: dashboardNumber(values, "page_size", 100, 1, historySize),
		refresh:  dashboardNumber(values, "refresh", 10, 0, 300),
	}
	settings.filter = values.Get("filter")
	if settings.filter != "masked" && settings.filter != "plain" {
		settings.filter = "all"
	}
	return settings
}

func (settings dashboardSettings) url(page int) string {
	query := url.Values{"filter": []string{settings.filter}, "page": []string{strconv.Itoa(page)}, "page_size": []string{strconv.Itoa(settings.pageSize)}, "refresh": []string{strconv.Itoa(settings.refresh)}}
	return "/guard/?" + query.Encode()
}

func usageURL(requestID string) string {
	return "/usage/events?" + url.Values{"range": []string{"all"}, "request_id": []string{requestID}}.Encode()
}

func seconds(duration time.Duration) string {
	if duration > 0 && duration < time.Millisecond {
		return "<0.001 秒"
	}
	return fmt.Sprintf("%.3f 秒", duration.Seconds())
}

func interval(from, to time.Time) string {
	if from.IsZero() || to.IsZero() {
		return "—"
	}
	return seconds(to.Sub(from))
}
