//go:build linux && !android

package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/store"
)

func TestStorectlRequiresExplicitTerminalConfirmation(t *testing.T) {
	challenge := store.ApprovalChallenge{
		Purpose: store.ApprovalActivate,
		Target:  store.SnapshotTarget{StoreID: "offered-store", Revision: 19, Checksum: "offered-snapshot", WireSHA256: "offered-wire"},
	}
	var out bytes.Buffer
	if _, err := readOperatorReview(strings.NewReader("reviewed\nrecord-1\n\nyes\n"), &out, challenge, false); err == nil {
		t.Fatal("ordinary yes granted an execution approval")
	}
	review, err := readOperatorReview(strings.NewReader("reviewed\nrecord-1\n\nAPPROVE\n"), &out, challenge, false)
	if err != nil || review.Record != "record-1" || review.History != store.HistoryReviewed || review.VerifiedImage != nil {
		t.Fatalf("explicit review returned %+v, %v", review, err)
	}
	if !strings.Contains(out.String(), "offered-snapshot") {
		t.Fatal("operator was not shown the exact challenge identity")
	}
}

func TestStorectlDoesNotCopyChallengedDeviceEvidence(t *testing.T) {
	challenge := store.ApprovalChallenge{
		Purpose: store.ApprovalRecover,
		Target:  store.SnapshotTarget{StoreID: "offered-store", Revision: 19, Checksum: "offered-snapshot", WireSHA256: "offered-wire"},
	}
	var out bytes.Buffer
	body := "device_fault\nincident-42\nlast-store\n12\nlast-digest\nseparate-store\n14\nseparate-digest\nseparate-wire\nRECOVER\n"
	review, err := readOperatorReview(strings.NewReader(body), &out, challenge, true)
	if err != nil {
		t.Fatal(err)
	}
	if review.VerifiedImage == nil || review.VerifiedImage.StoreID != "separate-store" ||
		review.VerifiedImage.Revision != 14 || review.VerifiedImage.Checksum != "separate-digest" ||
		review.VerifiedImage.WireSHA256 != "separate-wire" {
		t.Fatalf("verified device evidence was inferred from the challenge: %+v", review.VerifiedImage)
	}
	if review.Checkpoint == nil || review.Checkpoint.StoreID != "last-store" || review.Checkpoint.MinimumRevision != 12 ||
		review.Checkpoint.Checksum != "last-digest" {
		t.Fatalf("independent checkpoint was not retained: %+v", review.Checkpoint)
	}
}
