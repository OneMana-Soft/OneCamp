package entityLinkBusiness

import (
	"context"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
)

// A mail is open to its mailbox's owner alone, by an id that names them and a
// conversation shaped as Gmail's: nobody else, and no id that names no one,
// learns anything of it.
func TestAMailIsOpenToItsOwnerAlone(t *testing.T) {
	owner := "7d0b5e6a-3c1e-4f55-9a43-1f0a8b0c2d11"
	mine := MailRef("7D0B5E6A-3C1E-4F55-9A43-1F0A8B0C2D11", "18c2f3a9b0d4e5f6")
	other := MailRef("2b7e3a1f-9a43-4f55-8d11-0c2d1f0a8b7e", "18c2f3a9b0d4e5f6")
	ids := []string{mine, other, owner + ":no/such*thread", "18c2f3a9b0d4e5f6", ""}
	got, err := readMail(context.Background(), accessBusiness.Subject{UserUUID: owner}, ids)
	if err != nil {
		t.Fatal(err)
	}
	if e := got[mine]; e.Access != AccessOK || e.Data["thread_id"] != "18c2f3a9b0d4e5f6" {
		t.Errorf("the owner's own mail: %+v", e)
	}
	if len(got) != 1 {
		t.Errorf("answered %d mails, want the owner's one: %+v", len(got), got)
	}
	if got, _ := readMail(context.Background(), accessBusiness.Subject{}, ids); len(got) != 0 {
		t.Errorf("someone with no id read %+v", got)
	}
}
