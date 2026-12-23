package gcs

import (
	"errors"
	"net/http"
	"testing"

	"github.com/KARTIKrocks/objstore"
)

// A size limit this backend cannot enforce must fail, not be dropped.
func TestSignedURL_ContentLengthNotSupported(t *testing.T) {
	st := &Storage{}
	got, err := st.SignedURL(t.Context(), "a.jpg",
		objstore.WithMethod(http.MethodPut), objstore.WithSignedContentLength(1024))
	if !errors.Is(err, objstore.ErrNotImplemented) {
		t.Errorf("url=%q error=%v, want ErrNotImplemented", got, err)
	}
}

func TestSignedURL_ContentLengthInvalid(t *testing.T) {
	st := &Storage{}
	for _, n := range []int64{0, -1} {
		got, err := st.SignedURL(t.Context(), "a.jpg",
			objstore.WithMethod(http.MethodPut), objstore.WithSignedContentLength(n))
		if !errors.Is(err, objstore.ErrInvalidConfig) {
			t.Errorf("n=%d: url=%q error=%v, want ErrInvalidConfig", n, got, err)
		}
	}
}
