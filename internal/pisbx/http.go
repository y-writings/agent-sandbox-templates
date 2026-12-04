package pisbx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"
)

func httpClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func parseModelIDs(raw []byte) ([]string, error) {
	var result struct {
		Data []struct{ ID string }
	}
	if err := json.Unmarshal(raw, &result); err != nil {
		return nil, err
	}
	if result.Data == nil {
		return nil, errors.New("model response has no data array")
	}
	var ids []string
	for _, item := range result.Data {
		if strings.TrimSpace(item.ID) != "" {
			ids = append(ids, item.ID)
		}
	}
	return ids, nil
}

func (a *app) hostModelIDs(port string) ([]string, error) {
	req, err := http.NewRequestWithContext(a.ctx, http.MethodGet, "http://127.0.0.1:"+port+"/v1/models", nil)
	if err != nil {
		return nil, err
	}
	res, err := httpClient(5 * time.Second).Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("LM Studio models: HTTP %d", res.StatusCode)
	}
	const maxSize = 8 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, maxSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxSize {
		return nil, errors.New("LM Studio model list is too large")
	}
	return parseModelIDs(body)
}

func (a *app) update() error {
	digest, err := registryDigest(a.ctx, httpClient(30*time.Second), a.template.imageRepo())
	if err != nil {
		return err
	}
	if err := removeFile(filepath.Join(a.home, "verified.stamp")); err != nil {
		return err
	}
	if err := writeFile(filepath.Join(a.home, "image.digest"), []byte(digest+"\n")); err != nil {
		return err
	}
	a.say("recorded %s for new sandboxes", digest)
	a.info("Run %s verify before starting %s again.", a.template.cli(), a.template.displayName)
	return nil
}
