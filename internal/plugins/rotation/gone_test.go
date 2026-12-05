package rotation

import (
	"context"
	"testing"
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
	var removed bool
	for _, r := range audit.records {
		removed = removed || (r.action == "rotation.remove" && r.actorID != "")
	}
	if !removed {
		t.Fatalf("no audit entry: %+v", audit.records)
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
