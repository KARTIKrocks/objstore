package azure

import (
	"encoding/base64"
	"errors"
	"net/http"
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/storage/azblob"
	"github.com/KARTIKrocks/objstore"
)

// A size limit this backend cannot enforce must fail, not be dropped.
func TestSignedURL_ContentLengthNotSupported(t *testing.T) {
	// Shared-key credentials, so that only the size limit can make signing fail.
	cred, err := azblob.NewSharedKeyCredential("account", base64.StdEncoding.EncodeToString([]byte("key")))
	if err != nil {
		t.Fatal(err)
	}
	st := &Storage{sharedKey: cred, config: Config{AccountName: "account", ContainerName: "ctr"}}
	if _, err := st.SignedURL(t.Context(), "a.jpg", objstore.WithMethod(http.MethodPut)); err != nil {
		t.Fatalf("unrestricted PUT: %v", err)
	}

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
