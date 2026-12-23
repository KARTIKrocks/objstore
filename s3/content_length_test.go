package s3

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"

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
	// The header's value is not in the URL, so check it through the signature:
	// signing the same request by hand must match for this size and no other.
	raw, err := store.SignedURL(t.Context(), "a.jpg",
		objstore.WithMethod(http.MethodPut), objstore.WithSignedContentLength(1024))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := resign(t, raw, 1024), signature(t, raw); got != want {
		t.Errorf("signature for 1024 bytes = %s, want %s", got, want)
	}
	if resign(t, raw, 1025) == signature(t, raw) {
		t.Error("URL also matches a 1025 byte body")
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

func signature(t *testing.T, raw string) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query().Get("X-Amz-Signature")
}

// resign signs the request behind a presigned PUT URL again, for a body of the
// given size, and returns the resulting signature.
func resign(t *testing.T, raw string, size int64) string {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	at, err := time.Parse("20060102T150405Z", q.Get("X-Amz-Date"))
	if err != nil {
		t.Fatal(err)
	}
	q.Del("X-Amz-Signature")
	u.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, u.String(), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = size
	// The signer only covers a Content-Type the request carries.
	req.Header.Set("Content-Type", "image/jpeg")
	if !strings.Contains(q.Get("X-Amz-SignedHeaders"), "content-type") {
		req.Header.Del("Content-Type")
	}

	signed, _, err := v4.NewSigner().PresignHTTP(t.Context(),
		aws.Credentials{AccessKeyID: "key", SecretAccessKey: "secret"},
		req, "UNSIGNED-PAYLOAD", "s3", "auto", at,
		func(o *v4.SignerOptions) { o.DisableURIPathEscaping = true })
	if err != nil {
		t.Fatal(err)
	}
	return signature(t, signed)
}
