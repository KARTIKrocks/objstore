package s3

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/KARTIKrocks/objstore"
)

func TestSignedURL_ContentLength(t *testing.T) {
	store, err := New(t.Context(), DefaultConfig().
		WithBucket("bucket").
		WithRegion("auto").
		WithEndpoint("https://s3.invalid").
		WithCredentials("key", "secret").
		WithPathStyle(true))
	if err != nil {
		t.Fatal(err)
	}

	signedHeaders := func(opts ...objstore.SignedURLOption) []string {
		t.Helper()
		raw, err := store.SignedURL(t.Context(), "a.jpg", append(opts, objstore.WithMethod(http.MethodPut))...)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(u.Query().Get("X-Amz-SignedHeaders"), ";")
	}

	has := func(headers []string) bool {
		for _, h := range headers {
			if h == "content-length" {
				return true
			}
		}
		return false
	}

	if h := signedHeaders(objstore.WithSignedContentLength(1024)); !has(h) {
		t.Errorf("signed headers %v lack content-length", h)
	}
	if h := signedHeaders(); has(h) {
		t.Errorf("signed headers %v include content-length without the option", h)
	}

	_, err = store.SignedURL(t.Context(), "a.jpg",
		objstore.WithMethod(http.MethodPut), objstore.WithSignedContentLength(0))
	if !errors.Is(err, objstore.ErrInvalidConfig) {
		t.Errorf("error = %v, want ErrInvalidConfig", err)
	}
}
