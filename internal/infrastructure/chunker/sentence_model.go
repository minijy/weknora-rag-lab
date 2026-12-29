package chunker

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var sentenceClient = &http.Client{
	Transport:     &http.Transport{MaxIdleConnsPerHost: 4, IdleConnTimeout: 30 * time.Second},
	Timeout:       2 * time.Second,
	CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
}

func sentenceModelBreaks(text, endpoint string) ([]int, string) {
	if endpoint == "" {
		return nil, "sat_unconfigured"
	}
	if len(text) > 64<<10 {
		return nil, "sat_input_too_large"
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil ||
		(u.Hostname() != "127.0.0.1" && u.Hostname() != "::1") {
		return nil, "sat_invalid_local_endpoint"
	}
	data, _ := json.Marshal(struct {
		Text string `json:"text"`
	}{text})
	resp, err := sentenceClient.Post(endpoint, "application/json", bytes.NewReader(data))
	if err != nil {
		return nil, "sat_unavailable_or_timeout"
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "sat_backend_error"
	}
	var result struct {
		Segments []string `json:"segments"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 512<<10)).Decode(&result) != nil ||
		len(result.Segments) == 0 || strings.Join(result.Segments, "") != text {
		return nil, "sat_invalid_source_boundaries"
	}
	var breaks []int
	end := 0
	for _, segment := range result.Segments {
		if segment != "" {
			end += runeLen(segment)
			breaks = append(breaks, end)
		}
	}
	return breaks, ""
}
