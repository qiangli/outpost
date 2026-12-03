package agent

import (
	"testing"
	"time"
)

func TestChatGrantUsesFreshPairingCopy(t *testing.T) {
	grants := NewHostGrants("owner@example.test")
	const source = "pairing"
	const owner = "owner@example.test"
	const contact = "contact@example.test"
	withContact := &GrantCopy{Owner: owner, Revision: 1, Members: []GrantMember{{Email: contact}}}

	grants.Update("another-pairing", withContact)
	if grants.ActiveChatMember(source, owner, contact) {
		t.Fatal("a different pairing vouched for a chat member")
	}
	grants.Update(source, withContact)
	if !grants.ActiveChatMember(source, owner, contact) {
		t.Fatal("fresh member rejected")
	}
	if grants.ActiveChatMember(source, "other@example.test", contact) {
		t.Fatal("a copy belonging to a different owner was accepted")
	}

	grants.refreshed[source] = time.Now().Add(-time.Minute)
	if grants.ActiveChatMember(source, owner, contact) {
		t.Fatal("stale copy accepted")
	}
	if grants.Update(source, withContact) || !grants.ActiveChatMember(source, owner, contact) {
		t.Fatal("an unchanged revision should still refresh the copy")
	}
	grants.Update(source, &GrantCopy{Owner: owner, Revision: 2})
	if grants.ActiveChatMember(source, owner, contact) {
		t.Fatal("revoked member accepted")
	}
}
