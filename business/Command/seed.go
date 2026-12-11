package business

import (
	"context"
	"errors"

	"github.com/akashc777/OneCamp/helpers"
	slashModel "github.com/akashc777/OneCamp/models/postgres/SlashCommand"
)

// builtinSpec describes a built-in command for catalog seeding.
type builtinSpec struct {
	command     string
	description string
	usageHint   string
	execMode    string
	response    string // ephemeral | in_channel
}

// builtinCatalog is the source of truth for the org-scoped built-in commands
// surfaced in the composer typeahead. Handlers are wired in builtins.go;
// reminder/poll have their own files. Each has its handler in the build
// (catalogEdition_test.go).
var builtinCatalog = []builtinSpec{
	{"remind", "Set a reminder for yourself, a person, or a channel", "[me|@who|#channel] <what> <when>", slashModel.ExecDeferred, "ephemeral"},
	{"dm", "Send a direct message from anywhere", "@person [message]", slashModel.ExecInline, "ephemeral"},
	{"msg", "Send a message to another channel", "#channel [message]", slashModel.ExecInline, "ephemeral"},
	{"shrug", `Append ¯\_(ツ)_/¯ to your message`, "[message]", slashModel.ExecInline, "ephemeral"},
	{"me", "Display an action in italics", "<text>", slashModel.ExecInline, "ephemeral"},
	{"status", "Set a custom status with emoji", "[:emoji:] [text]", slashModel.ExecInline, "ephemeral"},
	{"away", "Mark yourself as away", "", slashModel.ExecInline, "ephemeral"},
	{"active", "Mark yourself as active", "", slashModel.ExecInline, "ephemeral"},
	{"dnd", "Pause notifications (Do Not Disturb)", "[duration | off]", slashModel.ExecInline, "ephemeral"},
	{"search", "Search messages in the workspace", "<query>", slashModel.ExecInline, "ephemeral"},
	{"shortcuts", "View keyboard shortcuts", "", slashModel.ExecInline, "ephemeral"},
	{"apps", "Browse and install apps", "[name]", slashModel.ExecInline, "ephemeral"},
	{"collapse", "Collapse inline images and link previews", "", slashModel.ExecInline, "ephemeral"},
	{"expand", "Expand collapsed images and link previews", "", slashModel.ExecInline, "ephemeral"},
	{"poll", "Create a quick poll", `"Question?" "Option 1" "Option 2"`, slashModel.ExecInteractive, "in_channel"},
	{"giphy", "Search and send a GIF", "<search term>", slashModel.ExecInteractive, "ephemeral"},
	{"feedback", "Send feedback to the workspace admins", "<message>", slashModel.ExecInline, "ephemeral"},
	// A channel's buttons, typed (channelCommands.go): each one allowed to
	// whoever its button is.
	{"join", "Join this channel, or a public one by name", "[#channel]", slashModel.ExecInline, "ephemeral"},
	{"leave", "Leave this channel", "", slashModel.ExecInline, "ephemeral"},
	{"invite", "Add someone to this channel", "@person", slashModel.ExecInline, "ephemeral"},
	{"topic", "Set this channel's topic", "<new topic>", slashModel.ExecInline, "ephemeral"},
	{"rename", "Rename this channel", "<new name>", slashModel.ExecInline, "ephemeral"},
	{"archive", "Archive this channel", "", slashModel.ExecInline, "ephemeral"},
	{"mute", "Mute this channel, or unmute it", "", slashModel.ExecInline, "ephemeral"},
}

// SeedBuiltinCommands upserts the org-scoped built-in command catalog at
// startup. Idempotent: re-running updates descriptions/usage without
// duplicating rows (the unique index on command+scope handles conflicts).
// A built-in an earlier build seeded and this one doesn't leaves every "/"
// menu: the edition without AI kept offering /ask, which nothing answered.
// A name the workspace already gave its own command (an app's) stays the
// workspace's: the built-in never takes it over (ErrCommandKept), and the
// log says so once per name.
func SeedBuiltinCommands(ctx context.Context) {
	seeded := make([]string, 0, len(builtinCatalog))
	for _, b := range builtinCatalog {
		seeded = append(seeded, b.command)
		usage := b.usageHint
		cmd := &slashModel.SlashCommand{
			Command:      b.command,
			Description:  b.description,
			ExecMode:     b.execMode,
			ScopeType:    "org",
			ResponseType: b.response,
			IsBuiltin:    true,
			IsEnabled:    true,
		}
		if usage != "" {
			cmd.UsageHint = &usage
		}
		switch err := slashModel.UpsertCommand(ctx, cmd); {
		case errors.Is(err, slashModel.ErrCommandKept):
			// Org scope is the whole workspace: it has no id of its own.
			helpers.MessageLogs.InfoLog.Printf("business/Command/SeedBuiltinCommands: org %s has its own /%s, so the built-in leaves it as it is",
				orgOf(cmd), b.command)
		case err != nil:
			helpers.LogErrorWithContext(ctx, "business/Command/SeedBuiltinCommands upsert %s err: %+v", b.command, err)
		}
	}
	retired, err := slashModel.RetireBuiltinCommandsExcept(ctx, seeded)
	if err != nil {
		helpers.LogErrorWithContext(ctx, "business/Command/SeedBuiltinCommands retire err: %+v", err)
	} else if retired > 0 {
		bumpCatalogVersion(ctx)
	}
	helpers.MessageLogs.InfoLog.Printf("Seeded %d built-in slash commands, retired %d", len(builtinCatalog), retired)
}

// orgOf names the org a seeded command is scoped to for a log line: a hash of
// its id, or "workspace" for the org scope, which is the whole install.
func orgOf(c *slashModel.SlashCommand) string {
	if c.ScopeEntityId == nil {
		return "workspace"
	}
	return helpers.HashString(c.ScopeEntityId.String())
}
