package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/openimsdk/openmeeting-server/pkg/common/storage/model"
)

func TestCleanupUsersZeroCandidatesPrintsSummary(t *testing.T) {
	for _, apply := range []bool{false, true} {
		var buf bytes.Buffer
		err := cleanupUsers(context.Background(), nil, apply, &buf, func(context.Context, *model.User, []string) error {
			t.Fatalf("removeFn should not be called when there are 0 candidates")
			return nil
		})
		if err != nil {
			t.Fatalf("cleanupUsers(apply=%t) returned error: %v", apply, err)
		}
		want := fmt.Sprintf("apply=%t candidates=0\n", apply)
		if buf.String() != want {
			t.Fatalf("got %q, want %q", buf.String(), want)
		}
	}
}

func TestSafeErrorReasonRedactsURI(t *testing.T) {
	rawURI := "mongodb://admin:s3cr3tPass@internal-mongo.local:27017/openmeeting?authSource=admin"
	err := fmt.Errorf("connect failed for %s (host internal-mongo.local:27017): dial tcp timeout", rawURI)
	got := safeErrorReason(err, rawURI)
	for _, secret := range []string{rawURI, "s3cr3tPass", "internal-mongo.local:27017", "admin:s3cr3tPass"} {
		if strings.Contains(got, secret) {
			t.Fatalf("safeErrorReason leaked %q in %q", secret, got)
		}
	}
	if !strings.Contains(got, "dial tcp timeout") {
		t.Fatalf("safeErrorReason lost error reason: %q", got)
	}

	otherErr := errors.New("connect mongodb+srv://user:pw@cluster.example.net/db: context deadline exceeded")
	gotOther := safeErrorReason(otherErr, "")
	if strings.Contains(gotOther, "user:pw") || strings.Contains(gotOther, "cluster.example.net") {
		t.Fatalf("safeErrorReason leaked embedded URI in %q", gotOther)
	}
	if !strings.Contains(gotOther, "context deadline exceeded") {
		t.Fatalf("safeErrorReason lost error reason: %q", gotOther)
	}
}
