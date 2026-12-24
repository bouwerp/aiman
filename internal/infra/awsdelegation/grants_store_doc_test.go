package awsdelegation

import (
	"context"
	"testing"
)

// The AWS CLI prints PolicyVersion.Document as a JSON object, not a string.
func TestGrantsStoreReadDocumentObject(t *testing.T) {
	f := &grantsFakeCLI{answers: func(args []string) ([]byte, error) {
		if hasSub(args, "get-policy") {
			return []byte(`{"Policy":{"DefaultVersionId":"v2"}}`), nil
		}
		return []byte(`{"PolicyVersion":{"Document":{"Version": "2012-10-17", "Statement": []},"VersionId":"v2"}}`), nil
	}}
	doc, ver, exists, err := SessionPolicyStore{CLI: f, AccountID: "1"}.Read(context.Background(), "acme")
	if err != nil || !exists || ver != "v2" || doc != `{"Version":"2012-10-17","Statement":[]}` {
		t.Errorf("Read = %q %q %v %v", doc, ver, exists, err)
	}
}
