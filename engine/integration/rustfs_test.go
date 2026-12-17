//go:build integration

package integration

// cspell:ignore doub duplicacy nolint rustfs

import (
	"fmt"
	"os"
	"testing"
	"time"

	//nolint:staticcheck // S3 backend of duplicacy returns aws-sdk-go v1 errors,
	// and mongo-tools raises the module to v1.55.8 where it is deprecated
	"github.com/aws/aws-sdk-go/aws"
	//nolint:staticcheck // S3 backend of duplicacy returns aws-sdk-go v1 errors,
	// and mongo-tools raises the module to v1.55.8 where it is deprecated
	"github.com/aws/aws-sdk-go/aws/credentials"
	//nolint:staticcheck // S3 backend of duplicacy returns aws-sdk-go v1 errors,
	// and mongo-tools raises the module to v1.55.8 where it is deprecated
	"github.com/aws/aws-sdk-go/aws/session"
	//nolint:staticcheck // S3 backend of duplicacy returns aws-sdk-go v1 errors,
	// and mongo-tools raises the module to v1.55.8 where it is deprecated
	"github.com/aws/aws-sdk-go/service/s3"
)

// TestRustfs runs the scenario on a new bucket of the rustfs that
// scripts/tests/integration.sh starts. duplicacy creates no buckets, so the test makes
// one with aws-sdk-go; the script removes it with the data.
func TestRustfs(t *testing.T) {
	skipIfStopped(t)
	endpoint := requireEnv(t, "MEGA_DOUB_IT_RUSTFS_ENDPOINT")
	id := requireEnv(t, "MEGA_DOUB_IT_RUSTFS_ID")
	secret := requireEnv(t, "MEGA_DOUB_IT_RUSTFS_SECRET")
	data := requireEnv(t, "MEGA_DOUB_IT_RUSTFS_DATA")
	command := requireEnv(t, "MEGA_DOUB_IT_RUSTFS_COMMAND")
	bucket := fmt.Sprintf("mega-doub-it-%d-%d", time.Now().UnixNano(), os.Getpid())
	// The client is configured as duplicacy configures it for minio://.
	sess, err := session.NewSession(&aws.Config{
		Region:           aws.String("us-east-1"),
		Endpoint:         aws.String(endpoint),
		Credentials:      credentials.NewStaticCredentials(id, secret, ""),
		S3ForcePathStyle: aws.Bool(true),
		DisableSSL:       aws.Bool(true),
	})
	must(t, err)
	_, err = s3.New(sess).CreateBucket(&s3.CreateBucketInput{Bucket: aws.String(bucket)})
	must(t, err)
	runScenario(t,
		WithStorageURL("minio://us-east-1@"+endpoint+"/"+bucket+"/storage"),
		WithKeys(map[string]string{"s3_id": id, "s3_secret": secret}),
		WithInitDone("rustfs endpoint: "+endpoint, "rustfs data: "+data,
			"rustfs: "+command, "bucket "+bucket+": created with aws-sdk-go"))
}
