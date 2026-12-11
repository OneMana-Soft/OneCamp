package business

import (
	"context"
	"errors"
	"testing"

	accessBusiness "github.com/akashc777/OneCamp/business/Access"
)

// A kind of thing is followed by the rule its package registered: who may
// follow the one named, and what they hear with no choice made. Follow knows
// no kind but its own (docs); a table's rows, and any kind after them, come
// in through RegisterKind (gsheets-collab-02 B11).
func TestAKindIsFollowedByTheRuleItRegistered(t *testing.T) {
	store := followStore{}
	withFollowSeams(t, store)
	const kind = "test_followed_thing"
	var asked []string
	RegisterKind(kind, func(_ context.Context, w accessBusiness.Subject, id string) (string, error) {
		asked = append(asked, w.UserUUID+"|"+id)
		if w.UserUUID == awayID {
			return "", ErrNotFound
		}
		return ModeNone, nil
	})
	ctx := context.Background()
	st, err := Get(ctx, who(readID), kind, docID)
	if err != nil || st.Mode != ModeNone || st.Default != ModeNone || st.Chosen || st.ResourceKind != kind {
		t.Fatalf("a registered kind's default: %+v, %v", st, err)
	}
	if len(asked) != 1 || asked[0] != readID+"|"+docID {
		t.Errorf("the kind's rule was asked %v", asked)
	}
	if st, err := Set(ctx, who(readID), kind, docID, ModeAll); err != nil || st.Mode != ModeAll || !st.Chosen || store[readID] != ModeAll {
		t.Errorf("following all of it: %+v, %v, stored %q", st, err, store[readID])
	}
	if _, err := Set(ctx, who(awayID), kind, docID, ModeAll); !errors.Is(err, ErrNotFound) || store[awayID] != "" {
		t.Errorf("someone the rule refuses: %v, stored %q", err, store[awayID])
	}
	asked = nil
	if _, err := Get(ctx, who(readID), kind, "not-a-uuid"); !errors.Is(err, ErrNotFound) || len(asked) != 0 {
		t.Errorf("an id that names nothing: %v, and the rule was asked %v", err, asked)
	}
	if _, err := Get(ctx, who(readID), "test_never_registered", docID); !errors.Is(err, ErrUnknownKind) {
		t.Errorf("a kind nobody registered: %v", err)
	}
}

// A kind is registered once, from its package's init: a second rule for it,
// or a kind with no name, fails there.
func TestAKindIsRegisteredOnce(t *testing.T) {
	for _, kind := range []string{accessBusiness.KindDoc, ""} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("registering %q again was taken", kind)
				}
			}()
			RegisterKind(kind, func(context.Context, accessBusiness.Subject, string) (string, error) { return ModeNone, nil })
		}()
	}
}
