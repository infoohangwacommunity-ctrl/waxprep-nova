// The real-endpoint contract behind its own build tag: the whole shared
// provider suite against the endpoint the environment names, with the
// environment's credentials. The default suite must never skip a test —
// the evidence audit fails every skip — so this contract compiles only
// when it is asked for by name:
//
//	go test -tags s3real ./internal/objectstore/internal/s3provider -run TestRealEndpointContract
//
// with WAXPREP_TEST_S3_ENDPOINT, WAXPREP_TEST_S3_ACCESS_KEY,
// WAXPREP_TEST_S3_SECRET_KEY and WAXPREP_TEST_S3_BUCKET naming one
// reachable S3-compatible endpoint and its credentials. Running the
// tagged suite without the variables named is a hard failure, never a
// skip: the tag is the intent, and the intent is honored or refused.

//go:build s3real

package s3provider

import (
	"os"
	"testing"

	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/objectmodel"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/objectstore/internal/providertest"
	"github.com/infoohangwacommunity-ctrl/waxprep-nova/internal/secrets"
)

func TestRealEndpointContract(t *testing.T) {
	endpoint := os.Getenv("WAXPREP_TEST_S3_ENDPOINT")
	accessKey := os.Getenv("WAXPREP_TEST_S3_ACCESS_KEY")
	secretKey := os.Getenv("WAXPREP_TEST_S3_SECRET_KEY")
	bucket := os.Getenv("WAXPREP_TEST_S3_BUCKET")
	if endpoint == "" || accessKey == "" || secretKey == "" || bucket == "" {
		t.Fatal("the tagged real-endpoint contract requires WAXPREP_TEST_S3_ENDPOINT, WAXPREP_TEST_S3_ACCESS_KEY, WAXPREP_TEST_S3_SECRET_KEY and WAXPREP_TEST_S3_BUCKET")
	}
	credentials := secrets.New("object-storage-credentials", []byte(accessKey+"\n"+secretKey))
	providertest.RunContract(t, func(t providertest.TB) objectmodel.Provider {
		driver, err := New(Config{
			Endpoint:       endpoint,
			Region:         testRegion,
			Bucket:         bucket,
			ForcePathStyle: true,
		}, credentials, fixedClock())
		if err != nil {
			t.Fatalf("constructing the real-endpoint provider failed: %v", err)
		}
		return driver
	})
}
