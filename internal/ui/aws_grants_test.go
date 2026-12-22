package ui

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/bouwerp/aiman/internal/infra/awsdelegation"
)

func TestGrantsDocumentKeepsLockAndCaps(t *testing.T) {
	lock := []json.RawMessage{json.RawMessage(grantsLock0)}
	doc, err := grantsDocument(lock, []awsdelegation.Grant{grantLogs}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc, `"Statement":[`+grantsLock0+`,`) {
		t.Fatalf("lock not first byte for byte: %s", doc)
	}
	if _, err := grantsDocument(lock, []awsdelegation.Grant{grantLogs}, 50); err == nil || !strings.Contains(err.Error(), "50") {
		t.Fatalf("over the cap: err = %v, want one naming the cap", err)
	}
}

func TestSplitGrantList(t *testing.T) {
	got := splitGrantList(" s3:GetObject, s3:ListBucket\tsqs:* ,")
	if want := []string{"s3:GetObject", "s3:ListBucket", "sqs:*"}; !slices.Equal(got, want) {
		t.Fatalf("splitGrantList = %v, want %v", got, want)
	}
}

func TestAWSGrantsCloseForgetsTypedKey(t *testing.T) {
	installGrantsRPC(t, "sso")
	installGrantsIAM(t, true, grantLogs)
	m, _ := grantsFeed(t, grantsModel(false), pressKey("g"))
	m = grantsType(t, m, grantsKeyID, nil)
	m, _ = grantsFeed(t, m, pressKey("enter"))
	m = grantsType(t, m, grantsSecret, nil)
	m, _ = grantsFeed(t, m, pressKey("enter"))
	if m.grants.secret == "" {
		t.Fatal("the typed secret was not taken")
	}
	m, _ = grantsFeed(t, m, pressKey("esc"))
	if m.GrantsOpen() || m.grants.secret != "" || m.grants.keyID != "" {
		t.Fatal("esc must close the page and forget the typed key")
	}
}

func TestAWSGrantsDuplicateSidRefused(t *testing.T) {
	installGrantsRPC(t, "sso")
	dup, err := awsdelegation.NewGrant([]string{"s3:PutObject"}, []string{"arn:aws:s3:::uploads/*"}, "")
	if err != nil {
		t.Fatal(err)
	}
	iam := installGrantsIAM(t, true, grantLogs, grantJobs, dup)
	m := openGrants(t, grantsModel(true))
	m = addGrant(t, m, "s3:PutObject", "arn:aws:s3:::uploads/*")
	if m.grants.stage == grantsStageConfirm || !strings.Contains(grantsView(m), "already granted") {
		t.Fatalf("an equal grant must be refused before the diff:\n%s", grantsView(m))
	}
	if len(iam.mutatingCalls()) != 0 {
		t.Fatal("wrote before confirm")
	}
}
