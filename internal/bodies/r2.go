package bodies

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// R2 stores bodies in a Cloudflare R2 bucket through its S3-compatible API.
// Object keys are chosen by the index and are never user input: a body key with
// a slash in it would still be encoded correctly, but there is no reason to
// allow one.
type R2 struct {
	endpoint string
	bucket   string
	signer   *Signer
	client   *http.Client
}

// NewR2 builds the R2 body store.
func NewR2(endpoint, bucket, region, accessKey, secretKey string) *R2 {
	return &R2{
		endpoint: strings.TrimRight(endpoint, "/"),
		bucket:   bucket,
		signer: &Signer{
			AccessKey: accessKey,
			SecretKey: secretKey,
			Region:    region,
		},
		client: &http.Client{Timeout: 30 * time.Second},
	}
}

// Put writes one object.
func (r *R2) Put(ctx context.Context, key string, data []byte) error {
	request, err := r.request(ctx, http.MethodPut, key, bytes.NewReader(data))
	if err != nil {
		return err
	}
	request.ContentLength = int64(len(data))
	request.Header.Set("Content-Type", "application/octet-stream")
	r.signer.Sign(request, data)
	response, err := r.client.Do(request)
	if err != nil {
		return fmt.Errorf("r2 put failed: %w", err)
	}
	defer response.Body.Close()
	await := awaitBody(response.Body)
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("r2 answered HTTP %d: %s", response.StatusCode,
			strings.TrimSpace(string(await)))
	}
	return nil
}

// Get reads one object.
func (r *R2) Get(ctx context.Context, key string) ([]byte, error) {
	request, err := r.request(ctx, http.MethodGet, key, nil)
	if err != nil {
		return nil, err
	}
	r.signer.Sign(request, nil)
	response, err := r.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("r2 get failed: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusNotFound {
		return nil, ErrNotFound
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, fmt.Errorf("r2 answered HTTP %d: %s", response.StatusCode,
			strings.TrimSpace(string(data)))
	}
	return data, nil
}

// Delete removes one object. A missing object succeeds.
func (r *R2) Delete(ctx context.Context, key string) error {
	request, err := r.request(ctx, http.MethodDelete, key, nil)
	if err != nil {
		return err
	}
	r.signer.Sign(request, nil)
	response, err := r.client.Do(request)
	if err != nil {
		return fmt.Errorf("r2 delete failed: %w", err)
	}
	defer response.Body.Close()
	await := awaitBody(response.Body)
	if response.StatusCode == http.StatusNotFound || (response.StatusCode >= 200 && response.StatusCode < 300) {
		return nil
	}
	return fmt.Errorf("r2 answered HTTP %d: %s", response.StatusCode,
		strings.TrimSpace(string(await)))
}

// Ping reads the bucket's metadata.
func (r *R2) Ping(ctx context.Context) error {
	request, err := r.request(ctx, http.MethodHead, "", nil)
	if err != nil {
		return err
	}
	r.signer.Sign(request, nil)
	response, err := r.client.Do(request)
	if err != nil {
		return fmt.Errorf("r2 is unreachable: %w", err)
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(response.Body, 4096))
	if response.StatusCode >= 200 && response.StatusCode < 400 {
		return nil
	}
	return fmt.Errorf("r2 answered HTTP %d for the bucket", response.StatusCode)
}

// Close releases the HTTP transport.
func (r *R2) Close() error {
	r.client.CloseIdleConnections()
	return nil
}

// request builds an object URL. The key is escaped per segment, the bucket is
// path-style (R2 accepts it and it avoids a wildcard DNS requirement).
func (r *R2) request(ctx context.Context, method, key string, body io.Reader) (*http.Request, error) {
	target := r.endpoint + "/" + escapeKey(r.bucket)
	if key != "" {
		target += "/" + escapeKey(key)
	}
	request, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, err
	}
	return request, nil
}

func escapeKey(key string) string {
	segments := strings.Split(strings.TrimLeft(key, "/"), "/")
	for i, segment := range segments {
		segments[i] = url.PathEscape(segment)
	}
	return strings.Join(segments, "/")
}

func awaitBody(body io.Reader) []byte {
	data, err := io.ReadAll(io.LimitReader(body, 64<<10))
	if err != nil {
		return nil
	}
	return data
}
