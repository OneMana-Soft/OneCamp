package helpers

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxFeedItemKeyBytes is the longest key a feed item is named by
// (inbox_marks.item_key's limit).
const maxFeedItemKeyBytes = 200

// MaxFeedItemKeys is the most feed keys one call names: a dismissal
// (business/Activity checkKeys) or a snooze of one folded Inbox row
// (business/SavedItem), a page of the feed's items at most.
const MaxFeedItemKeys = 20

// ValidFeedItemKeys is whether keys are what one call may name: one to
// MaxFeedItemKeys, each a ValidFeedItemKey. The one check of a dismissal's
// (business/Activity checkKeys) and a snooze's (business/SavedItem) keys.
// Pure.
func ValidFeedItemKeys(keys []string) bool {
	if len(keys) == 0 || len(keys) > MaxFeedItemKeys {
		return false
	}
	for _, k := range keys {
		if !ValidFeedItemKey(k) {
			return false
		}
	}
	return true
}

// ValidFeedItemKey is whether k is a key the Inbox's feed names an item by
// (business/Activity itemKey, UnifiedActivityItem.Key): a mention's, a
// comment's or a notice's kind, "|id|" and its record's id, short, one line.
// The app posts it back to take an item out of Priority (business/Activity
// checkKeys) or to snooze it (business/SavedItem's inbox entries); it is only
// ever matched inside the person's own feed, never resolved. Pure.
func ValidFeedItemKey(k string) bool {
	kind, id, ok := strings.Cut(k, "|id|")
	return ok && id != "" && len(k) <= maxFeedItemKeyBytes && utf8.ValidString(k) &&
		strings.IndexFunc(k, unicode.IsControl) < 0 &&
		(kind == "MENTION" || kind == "COMMENT" || kind == "NOTICE")
}
