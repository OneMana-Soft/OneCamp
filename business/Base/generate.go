package business

import (
	"context"
	"strings"
	"unicode/utf8"

	tableBusiness "github.com/akashc777/OneCamp/business/DataTable"
	tableAccess "github.com/akashc777/OneCamp/business/TableAccess"
	"github.com/google/uuid"
)

// Generate makes a base from a sentence (the AI edition; "AI is not enabled"
// where it is off): the asker's model drafts two to four tables linked to
// each other, with a few example rows (tableBusiness.DraftBase), and they are
// made, all or nothing, in a new base named as the model named it. The base
// is the asker's and private, and so is each table: the draft may quote what
// only they read (their DMs, private channels and docs, from the workspace
// context). They share it when they choose. The rows are the AI's, made for
// the asker (AIWriteKind). Who may: any member, as Create (nobody signed in
// is refused before the model is asked).
func Generate(ctx context.Context, prompt, workspaceContext string, actor tableBusiness.Actor) (*Made, error) {
	if actor.UserID == uuid.Nil {
		return nil, errNotMember
	}
	d, err := tableBusiness.DraftBase(ctx, actor, prompt, workspaceContext)
	if err != nil {
		return nil, err
	}
	drafted := actor
	drafted.Kind = tableBusiness.AIWriteKind(ctx)
	in := Input{Name: baseName(d.Name, "New base"), Icon: strings.ReplaceAll(d.Icon, "\x00", ""),
		Description: strings.ReplaceAll(d.Description, "\x00", ""), Visibility: tableAccess.BaseVisibilityPrivate}
	// What the model wrote never refuses the base: a NUL goes, too long is
	// cut, or none.
	if utf8.RuneCountInString(in.Description) > maxDescriptionLen {
		in.Description = string([]rune(in.Description)[:maxDescriptionLen])
	}
	if len(in.Icon) > maxIconLen {
		in.Icon = ""
	}
	return importInto(ctx, in, d.Import, drafted)
}
