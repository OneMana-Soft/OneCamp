package models

import "time"

// The rules a sidebar section can follow (chat_section_rule). A custom
// section has none: the person files conversations into it. A rule section
// lists what matches its rule, from what the person's sidebar already reads
// (the web's lib/nav/chatSections). Starred is a section too, its rows the
// person's stars. The API can keep its place on a node of rule "starred", but
// no control in the web makes one yet: Starred has no node, stays first and
// can't be moved, and its fold is the web sidebar's own (a cookie).
const (
	ChatSectionCustom   = ""
	ChatSectionUnread   = "unread"
	ChatSectionExternal = "external"
	ChatSectionAgents   = "agents"
	ChatSectionStarred  = "starred"
)

// DgraphChatSection is one of a person's sidebar sections as the sidebar
// reads it (slack-02 B1). Channels and DMs are the conversations filed in a
// custom one, each named by its uuid or grouping id alone.
type DgraphChatSection struct {
	Uid       string               `json:"uid,omitempty"`
	Uuid      string               `json:"chat_section_uuid,omitempty"`
	Name      string               `json:"chat_section_name"`
	Position  string               `json:"chat_section_position,omitempty"`
	Rule      string               `json:"chat_section_rule"`
	OnlyHere  bool                 `json:"chat_section_only_here"`
	Collapsed bool                 `json:"chat_section_collapsed"`
	CreatedAt *time.Time           `json:"chat_section_created_at,omitempty"`
	Channels  []ChatSectionChannel `json:"chat_section_channels,omitempty"`
	DMs       []ChatSectionDM      `json:"chat_section_dms,omitempty"`
}

// ChatSectionChannel is a channel filed in a section, by its uuid.
type ChatSectionChannel struct {
	Uuid string `json:"ch_uuid"`
}

// ChatSectionDM is a DM or group filed in a section, by its grouping id.
type ChatSectionDM struct {
	GroupingId string `json:"dm_grouping_id"`
}
