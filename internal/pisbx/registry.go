package pisbx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	imageRepository = "sbx/pi-image"
	ociIndex        = "application/vnd.oci.image.index.v1+json"
	dockerList      = "application/vnd.docker.distribution.manifest.list.v2+json"
)

func registryDigest(ctx context.Context, client *http.Client) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://auth.docker.io/token?service=registry.docker.io&scope=repository:"+imageRepository+":pull", nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Docker Hub authentication: HTTP %d", res.StatusCode)
	}
	var auth struct{ Token string }
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&auth); err != nil || auth.Token == "" {
		return "", errors.New("Docker Hub did not return a registry token")
	}
	req, err = http.NewRequestWithContext(ctx, http.MethodHead, "https://registry-1.docker.io/v2/"+imageRepository+"/manifests/latest", nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+auth.Token)
	req.Header.Set("Accept", ociIndex+", "+dockerList)
	res, err = client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Docker Hub manifest: HTTP %d", res.StatusCode)
	}
	mediaType, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
	digest := strings.TrimSpace(res.Header.Get("Docker-Content-Digest"))
	if (mediaType != ociIndex && mediaType != dockerList) || !imageHash.MatchString(digest) {
		return "", errors.New("Docker Hub did not return a valid image index digest")
	}
	return digest, nil
}
