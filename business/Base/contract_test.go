package business

import (
	"testing"

	"github.com/google/uuid"
)

// The "Tables" base keeps the id every table was answered with before bases
// existed, and it is a version 4 uuid like every other id.
func TestTheTablesBaseKeepsItsDayZeroID(t *testing.T) {
	if DefaultBase != uuid.MustParse("7ab1e5ba-5e00-4000-8000-000000000001") {
		t.Errorf("the default base's id changed to %v: migration 644 made the base with the old one", DefaultBase)
	}
	if DefaultBase.Version() != 4 || DefaultBase.Variant() != uuid.RFC4122 {
		t.Errorf("the default base's id %v isn't a version 4 uuid like every other id", DefaultBase)
	}
}
