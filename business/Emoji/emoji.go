// Package business is a workspace's own emoji (chat B25b, PROGRAM.md D-M8):
// a name, up to ten aliases and a small picture, added by any member unless
// the admins keep that to themselves (policy chat.custom_emoji_admins_only),
// and deleted by whoever added it or an admin. A name or alias never shadows
// a standard emoji, and belongs to one live emoji at a time. Messages say a
// custom emoji as ":name:" text and reactions name it by its name, so a
// deleted one leaves its ":name:" as words.
package business

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"image"
	"image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	attachmentBusiness "github.com/akashc777/OneCamp/business/Attachment"
	policyBusiness "github.com/akashc777/OneCamp/business/Policy"
	emojiModel "github.com/akashc777/OneCamp/domain/CustomEmoji"
	userDomain "github.com/akashc777/OneCamp/domain/User"
	"github.com/akashc777/OneCamp/helpers"
	"github.com/akashc777/OneCamp/helpers/uploadsafe"
	"github.com/google/uuid"
)

const (
	// MaxBytes is the largest picture an emoji may have.
	MaxBytes = 256 << 10
	// MaxFrames is the most frames an animated GIF may have.
	MaxFrames = 50
	// MaxSide is the widest or tallest a picture may be, in pixels: it is
	// drawn at 16 to 32.
	MaxSide = 512
	// MaxAliases is how many other names one emoji may have.
	MaxAliases = 10
	// MaxLive is how many live custom emoji a workspace may hold: the list is
	// read whole by every app that draws them.
	MaxLive = 1000
)

// Refusal is a request the rules say no to, with the status and words the
// handler answers with.
type Refusal struct {
	Status int
	Msg    string
}

func (r *Refusal) Error() string { return r.Msg }

func refuse(status int, msg string) *Refusal { return &Refusal{Status: status, Msg: msg} }

var (
	errAdminsOnly = refuse(http.StatusForbidden, "Only workspace admins can add custom emoji here.")
	errNotYours   = refuse(http.StatusForbidden, "Only the person who added this emoji, or an admin, can delete it.")
	errNotThere   = refuse(http.StatusNotFound, "That emoji isn't there any more.")
	errFull       = refuse(http.StatusConflict, "This workspace has 1,000 custom emoji, the most it can have. Delete one first.")
	errPicture    = refuse(http.StatusBadRequest, "The picture has to be a PNG, JPG or GIF.")
	// ErrTooBig is a picture past MaxBytes, and POST /emoji's body past its cap.
	ErrTooBig  = refuse(http.StatusRequestEntityTooLarge, "The picture has to be under 256 KB.")
	errTooWide = refuse(http.StatusBadRequest, "The picture can be at most 512 by 512 pixels.")
	errFrames  = refuse(http.StatusBadRequest, "An animated GIF can have at most 50 frames.")
)

// name is what a custom emoji's name and each alias may be: lower-case
// letters, digits, "_", "-" and "+", starting with a letter or digit, up to
// 64 characters (the migration's check says the same of names).
var name = regexp.MustCompile(`^[a-z0-9][a-z0-9_+-]{0,63}$`)

// standardNames is every standard emoji's short name and alias, the ones the
// web app's picker offers (emoji-mart data 1.2.1, set 15: its emojis' ids and
// its aliases, one a line). Made by
// node -e 'const d=require("@emoji-mart/data");console.log([...new Set([...Object.keys(d.emojis),...Object.keys(d.aliases)])].sort().join("\n"))'
//
//go:embed standard.txt
var standardNames string

var standard = func() map[string]bool {
	m := map[string]bool{}
	for _, n := range strings.Fields(standardNames) {
		m[n] = true
	}
	return m
}()

// Standard is whether n is a standard emoji's name or alias. Pure.
func Standard(n string) bool { return standard[n] }

// Names checks an emoji's name and aliases: each the right shape, none a
// standard emoji's, none twice, at most MaxAliases aliases. It answers them
// trimmed and lower-cased, aliases in order. Pure.
func Names(n string, aliases []string) (string, []string, *Refusal) {
	n = strings.ToLower(strings.Trim(strings.TrimSpace(n), ":"))
	seen := map[string]bool{}
	var out []string
	for _, a := range append([]string{n}, aliases...) {
		a = strings.ToLower(strings.Trim(strings.TrimSpace(a), ":"))
		if a == "" && len(seen) > 0 {
			continue
		}
		if !name.MatchString(a) {
			return "", nil, refuse(http.StatusBadRequest, "\""+a+"\" can't be an emoji's name: use lower-case letters, digits, _, - or +, up to 64 of them.")
		}
		if Standard(a) {
			return "", nil, refuse(http.StatusConflict, ":"+a+": is a standard emoji already. Choose another name.")
		}
		if seen[a] {
			continue
		}
		seen[a] = true
		out = append(out, a)
	}
	if len(out)-1 > MaxAliases {
		return "", nil, refuse(http.StatusBadRequest, "An emoji can have at most 10 aliases.")
	}
	return out[0], out[1:], nil
}

// Picture checks an emoji's picture: under MaxBytes, a PNG, JPEG or GIF by
// its bytes (never its name), whole, at most MaxSide a side, and a GIF of at
// most MaxFrames frames. Pure.
func Picture(body []byte) *Refusal {
	if len(body) > MaxBytes {
		return ErrTooBig
	}
	kind := http.DetectContentType(body)
	switch kind {
	case "image/png", "image/jpeg", "image/gif":
	default:
		return errPicture
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(body))
	if err != nil || "image/"+format != kind {
		return errPicture
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxSide || cfg.Height > MaxSide {
		return errTooWide
	}
	if kind == "image/gif" {
		// Counted before any frame is decoded: 240 blank frames fit in 256 KB
		// and would take 65 MB to decode only to be refused.
		frames, err := gifFrames(body, MaxFrames)
		if err != nil {
			return errPicture
		}
		if frames > MaxFrames {
			return errFrames
		}
		// Then each of its at most 50 frames decodes (at most 512 pixels a
		// side, so at most 13 MB), or it isn't a whole picture.
		if _, err := gif.DecodeAll(bytes.NewReader(body)); err != nil {
			return errPicture
		}
	}
	return nil
}

// gifFrames counts a GIF's frames by walking its blocks, decoding none, and
// stops counting once there are more than most. An error is a GIF whose
// blocks end early or hold a kind of block GIF has no name for.
func gifFrames(body []byte, most int) (int, error) {
	// The header (6 bytes) and the logical screen (7, its flags at 10), then
	// the global colour table when those flags say there is one.
	at := 13
	if len(body) < at {
		return 0, io.ErrUnexpectedEOF
	}
	at += colourTable(body[10])
	frames := 0
	for at < len(body) {
		kind := body[at]
		at++
		switch kind {
		case 0x3B: // the trailer
			return frames, nil
		case 0x21: // an extension: its label, then its sub-blocks
			at++
		case 0x2C: // a frame: where it sits (8 bytes) and its flags, its own
			// colour table, the LZW code size, then its sub-blocks
			frames++
			if frames > most {
				return frames, nil
			}
			if at+9 > len(body) {
				return 0, io.ErrUnexpectedEOF
			}
			at += 9 + colourTable(body[at+8]) + 1
		default:
			return 0, errors.New("gif: a block GIF has no name for")
		}
		// Sub-blocks: a length byte and that many bytes, until a length of 0.
		for {
			if at >= len(body) {
				return 0, io.ErrUnexpectedEOF
			}
			n := int(body[at])
			at++
			if n == 0 {
				break
			}
			at += n
		}
	}
	return 0, io.ErrUnexpectedEOF
}

// colourTable is how many bytes the colour table a GIF's screen or frame
// flags name takes: 3 bytes a colour, 2 to the power of (size + 1) colours.
func colourTable(flags byte) int {
	if flags&0x80 == 0 {
		return 0
	}
	return 3 << (flags&7 + 1)
}

// View is an emoji as the apps get it.
type View struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Aliases   []string  `json:"aliases"`
	CreatedBy string    `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
	// Mine is whether the reader added it: they may delete it.
	Mine bool `json:"mine"`
}

func viewOf(e emojiModel.Emoji, reader uuid.UUID) View {
	aliases := e.Aliases
	if aliases == nil {
		aliases = []string{}
	}
	return View{ID: e.ID.String(), Name: e.Name, Aliases: aliases, CreatedBy: e.CreatedBy.String(), CreatedAt: e.CreatedAt, Mine: e.CreatedBy == reader}
}

// Seams for tests: the reads and writes, the policy and the store.
var (
	adminsOnly = func(ctx context.Context) bool {
		return policyBusiness.Policies.Bool(ctx, policyBusiness.ChatCustomEmojiAdminsOnly)
	}
	isAdmin    = userDomain.IsWorkspaceAdmin
	taken      = emojiModel.Taken
	insert     = emojiModel.Add
	list       = emojiModel.List
	live       = emojiModel.Live
	named      = emojiModel.Named
	pictureKey = emojiModel.PictureKey
	remove     = emojiModel.Delete
	store      = func(ctx context.Context, body []byte, file string, by uuid.UUID) (attachmentBusiness.Stored, error) {
		return attachmentBusiness.StoreUpload(ctx, bytes.NewReader(body), int64(len(body)), file, by,
			attachmentBusiness.StoreOptions{Safe: uploadsafe.Options{AllowInlineImages: true}})
	}
	unstore = attachmentBusiness.RemoveStored
)

// MayAdd is whether by may add custom emoji: any member, or only workspace
// admins when the admins said so.
func MayAdd(ctx context.Context, by uuid.UUID) bool {
	return !adminsOnly(ctx) || isAdmin(ctx, by.String())
}

// Add adds an emoji called n with aliases and the picture body (file is its
// name, for the store) as by, and answers it. The rules first (who, the
// names, the picture), then a read of the names so a taken one costs no
// upload; then the picture is stored (checked and scanned, as every upload)
// and the emoji and its picture's row are written together, the names checked
// again under the adds' lock. A picture whose rows can't be written is taken
// back.
func Add(ctx context.Context, by uuid.UUID, n string, aliases []string, body []byte, file string) (View, error) {
	if !MayAdd(ctx, by) {
		return View{}, errAdminsOnly
	}
	n, aliases, refusal := Names(n, aliases)
	if refusal != nil {
		return View{}, refusal
	}
	if refusal := Picture(body); refusal != nil {
		return View{}, refusal
	}
	all := append([]string{n}, aliases...)
	if t, err := taken(ctx, all); err != nil {
		return View{}, err
	} else if t != "" {
		return View{}, takenRefusal(t)
	}
	stored, err := store(ctx, body, file, by)
	if err != nil {
		return View{}, err
	}
	id := uuid.New()
	err = insert(ctx, emojiModel.New{ID: id, Name: n, Aliases: aliases, PictureID: stored.ID, ObjKey: stored.ObjKey, By: by}, MaxLive)
	if err != nil {
		if rerr := unstore(ctx, stored.ObjKey); rerr != nil {
			helpers.LogErrorWithContext(ctx, "business/Emoji Add taking back %s err: %+v", stored.ObjKey, rerr)
		}
		switch {
		case errors.Is(err, emojiModel.ErrTaken):
			return View{}, takenRefusal(n)
		case errors.Is(err, emojiModel.ErrFull):
			return View{}, errFull
		}
		return View{}, err
	}
	return View{ID: id.String(), Name: n, Aliases: aliases, CreatedBy: by.String(), CreatedAt: time.Now(), Mine: true}, nil
}

func takenRefusal(n string) *Refusal {
	return refuse(http.StatusConflict, ":"+n+": is taken by another custom emoji. Choose another name.")
}

// List is every live custom emoji, in name order, for reader. One read.
func List(ctx context.Context, reader uuid.UUID) ([]View, error) {
	got, err := list(ctx, MaxLive)
	if err != nil {
		return nil, err
	}
	out := make([]View, 0, len(got))
	for _, e := range got {
		out = append(out, viewOf(e, reader))
	}
	return out, nil
}

// Delete deletes the live emoji id as by: its adder or a workspace admin.
// Its messages' ":name:" stay as words, and its reactions say its name.
func Delete(ctx context.Context, by, id uuid.UUID) error {
	e, ok, err := live(ctx, id)
	if err != nil {
		return err
	}
	if !ok {
		return errNotThere
	}
	if e.CreatedBy != by && !isAdmin(ctx, by.String()) {
		return errNotYours
	}
	gone, err := remove(ctx, id)
	if err != nil {
		return err
	}
	if !gone {
		return errNotThere
	}
	return nil
}

// Resolve is the name of the live custom emoji that id names, by its name or
// an alias, and whether there is one. A standard emoji's id is never looked
// up: it is no custom emoji's.
func Resolve(ctx context.Context, id string) (string, bool, error) {
	if Standard(id) || !name.MatchString(id) {
		return "", false, nil
	}
	e, ok, err := named(ctx, id)
	if err != nil || !ok {
		return "", false, err
	}
	return e.Name, true, nil
}

// PictureKey is the obj_key of the picture of the live custom emoji called n
// (its name or an alias), "" when there's none: served as a profile picture
// is (controllers/User ServeEmoji).
func PictureKey(ctx context.Context, n string) (string, error) {
	if Standard(n) || !name.MatchString(n) {
		return "", nil
	}
	return pictureKey(ctx, n)
}

// AsRefusal is err as a Refusal, when it is one.
func AsRefusal(err error) (*Refusal, bool) {
	var r *Refusal
	if errors.As(err, &r) {
		return r, true
	}
	return nil, false
}
