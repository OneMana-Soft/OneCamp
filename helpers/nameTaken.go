package helpers

import "net/http"

// NameTaken is the one answer to a name that something else already has: a
// 409 with code "name_taken", the words the person reads and the name, for
// create, rename and a restore into a name that's taken since. Projects,
// teams and channels each say which namesake it is (business/Project,
// business/Team, business/Channel nameTaken.go); cause is the duplicate
// Postgres refused, if that is how it was found.
func NameTaken(name, msg string, cause error) *Refusal {
	return &Refusal{Code: "name_taken", Msg: msg, Status: http.StatusConflict, Name: name, Cause: cause}
}
