package rotation

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A rotating channel that was deleted takes its rotation with it: the job
// reports success and the slot is removed, which drops the job, instead of
// failing every tick forever (seen live: 127 failures in a row).
func TestADeletedChannelRemovesItsRotation(t *testing.T) {
	ops, _, audit, p, rc := setupRotation(t, finiteRetentionRC())
	ops.failWith["GetChannel"] = unknownChannelErr(rc.ChannelID)
	slot, _ := p.settings.RotationChannel("100", rc.ChannelID)

	if err := p.makeRotationJob("100", slot.ID)(context.Background()); err != nil {
		t.Fatalf("job returned %v, want nil", err)
	}
	if _, ok := p.settings.RotationChannel("100", rc.ChannelID); ok {
		t.Fatal("the deleted channel still rotates")
	}
	// One detail, so the card shows facts and a quoted reason, never a
	// "value: channel= -> reason=" change row; the slot is named by what
	// still stands, since a deleted channel's mention shows as #unknown.
	if len(audit.records) != 1 {
		t.Fatalf("audit %+v", audit.records)
	}
	r := audit.records[0]
	want := `channel=<#300> archive=<#200> interval=1d reason="the channel was deleted, so there is nothing left to rotate"`
	if r.action != "rotation.remove" || r.actorID != "system" || r.oldValue != "" || r.newValue != want {
		t.Fatalf("audit %+v", r)
	}
}

// A heads-up that finds its channel deleted removes the slot too, rather
// than failing again every cycle until the rotation itself next runs.
func TestAHeadsUpToADeletedChannelRemovesItsRotation(t *testing.T) {
	rc := noticeRC()
	ops, sched, _, p := setupNotice(t, rc)
	audit := &fakeAudit{}
	p.audit = audit
	sched.nextDue[rotationKey(rc)] = fixedNow.Add(6 * time.Minute)
	ops.failWith["CreateMessage"] = unknownChannelErr(rc.ChannelID)

	if err := p.postDueNotices(context.Background(), "100"); err != nil {
		t.Fatalf("postDueNotices: %v", err)
	}
	if _, ok := p.settings.RotationChannel("100", rc.ChannelID); ok {
		t.Fatal("the deleted channel still rotates")
	}
	if len(audit.records) != 1 || !strings.Contains(audit.records[0].newValue, "the channel was deleted") {
		t.Fatalf("audit %+v", audit.records)
	}
}

// Only gone removes it: a failed fetch keeps the slot and fails the run, so
// the scheduler retries.
func TestAFailedFetchKeepsTheRotation(t *testing.T) {
	ops, _, _, p, rc := setupRotation(t, finiteRetentionRC())
	ops.failWith["GetChannel"] = transientErr()
	slot, _ := p.settings.RotationChannel("100", rc.ChannelID)

	if err := p.makeRotationJob("100", slot.ID)(context.Background()); err == nil {
		t.Fatal("a failed fetch reported success")
	}
	if _, ok := p.settings.RotationChannel("100", rc.ChannelID); !ok {
		t.Fatal("a failed fetch removed the rotation")
	}
}
