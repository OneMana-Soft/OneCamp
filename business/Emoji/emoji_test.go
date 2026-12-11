package business

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	attachmentBusiness "github.com/akashc777/OneCamp/business/Attachment"
	emojiModel "github.com/akashc777/OneCamp/domain/CustomEmoji"
	"github.com/google/uuid"
)

func pngOf(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func gifOf(t *testing.T, frames int) []byte {
	t.Helper()
	g := &gif.GIF{}
	for i := 0; i < frames; i++ {
		g.Image = append(g.Image, image.NewPaletted(image.Rect(0, 0, 8, 8), color.Palette{color.Black, color.White}))
		g.Delay = append(g.Delay, 2)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func status(r *Refusal) int {
	if r == nil {
		return 0
	}
	return r.Status
}

// A custom emoji's name and aliases: the right shape, lower-cased, colons
// and blanks dropped, each once, at most ten aliases; and never a standard
// emoji's name or alias (D-M8), which would make ":smile:" mean two things.
func TestNamesRefuseAStandardEmojisNameAndKeepTheShape(t *testing.T) {
	n, aliases, r := Names(" :PartyParrot: ", []string{"birb", " ", "birb", ":party-time:"})
	if r != nil || n != "partyparrot" || !slices.Equal(aliases, []string{"birb", "party-time"}) {
		t.Fatalf("got %q %v %v", n, aliases, r)
	}
	for _, shadow := range []string{"smile", "100", "thumbsup", "tada", "white_check_mark"} {
		if _, _, r := Names(shadow, nil); status(r) != http.StatusConflict {
			t.Errorf("%s as a name: %v", shadow, r)
		}
		if _, _, r := Names("mine", []string{shadow}); status(r) != http.StatusConflict {
			t.Errorf("%s as an alias: %v", shadow, r)
		}
	}
	for _, bad := range []string{"", "a b", "_x", "x:y", "<b>", strings.Repeat("a", 65), "émoji"} {
		if _, _, r := Names(bad, nil); status(r) != http.StatusBadRequest {
			t.Errorf("%q: %v", bad, r)
		}
	}
	eleven := make([]string, 11)
	for i := range eleven {
		eleven[i] = "alias" + string(rune('a'+i))
	}
	if _, _, r := Names("many", eleven); status(r) != http.StatusBadRequest {
		t.Fatalf("eleven aliases: %v", r)
	}
	if _, _, r := Names("many", eleven[:10]); r != nil {
		t.Fatalf("ten aliases: %v", r)
	}
}

// The picture (D-M8): a PNG, JPG or GIF by its bytes, under 256 KB, at most
// 512 pixels a side, a GIF of at most 50 frames.
func TestPictureTakesOnlyASmallPNGJPGOrGIFOfFiftyFrames(t *testing.T) {
	var jpg bytes.Buffer
	if err := jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 64, 64)), nil); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string][]byte{"png": pngOf(t, 128, 128), "jpg": jpg.Bytes(), "gif of 50": gifOf(t, 50), "512 a side": pngOf(t, 512, 300)} {
		if r := Picture(body); r != nil {
			t.Errorf("%s: %v", name, r)
		}
	}
	if r := Picture(gifOf(t, 51)); r != errFrames {
		t.Errorf("51 frames: %v", r)
	}
	if r := Picture(pngOf(t, 513, 10)); r != errTooWide {
		t.Errorf("513 wide: %v", r)
	}
	if r := Picture(append(pngOf(t, 8, 8), make([]byte, MaxBytes)...)); r != ErrTooBig {
		t.Errorf("over 256 KB: %v", r)
	}
	if r := Picture(make([]byte, MaxBytes)); r != errPicture {
		t.Errorf("256 KB of nothing: %v", r)
	}
	for name, body := range map[string][]byte{
		"svg":          []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`),
		"html":         []byte("<html><body>hi</body></html>"),
		"a cut png":    pngOf(t, 64, 64)[:30],
		"gif header":   []byte("GIF89a\x10\x00\x10\x00garbage"),
		"empty":        nil,
		"webp-looking": append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), make([]byte, 64)...),
	} {
		if r := Picture(body); r != errPicture {
			t.Errorf("%s: %v", name, r)
		}
	}
}

// manyFrames is a GIF of frames blank side by side frames, made by encoding
// one and repeating its frame's blocks, so a long one costs nothing to make.
func manyFrames(t *testing.T, side, frames int) []byte {
	t.Helper()
	var b bytes.Buffer
	one := &gif.GIF{Image: []*image.Paletted{image.NewPaletted(image.Rect(0, 0, side, side), color.Palette{color.Black, color.White})}, Delay: []int{2}}
	if err := gif.EncodeAll(&b, one); err != nil {
		t.Fatal(err)
	}
	enc := b.Bytes()
	start := 13 + colourTable(enc[10])
	frame := enc[start : len(enc)-1]
	out := append([]byte{}, enc[:start]...)
	for i := 0; i < frames; i++ {
		out = append(out, frame...)
	}
	return append(out, 0x3B)
}

// A GIF's frames are counted before any is decoded: 240 blank frames of 512
// pixels a side fit under 256 KB, and decoding them all to count them took
// 65 MB a request before the refusal. Refused now with next to nothing
// allocated; a GIF whose blocks end early is no picture.
func TestAGIFsFramesAreCountedBeforeAnyIsDecoded(t *testing.T) {
	long := manyFrames(t, MaxSide, 240)
	if len(long) > MaxBytes {
		t.Fatalf("the 240-frame GIF is %d bytes, over the size check", len(long))
	}
	if n, err := gifFrames(manyFrames(t, 8, 7), MaxFrames); n != 7 || err != nil {
		t.Fatalf("7 frames counted as %d, %v", n, err)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	r := Picture(long)
	runtime.ReadMemStats(&after)
	if r != errFrames {
		t.Fatalf("240 frames: %v", r)
	}
	if used := after.TotalAlloc - before.TotalAlloc; used > 4<<20 {
		t.Errorf("refusing 240 frames allocated %d bytes, want under 4 MB", used)
	}
	if r := Picture(manyFrames(t, MaxSide, MaxFrames)); r != nil {
		t.Errorf("50 frames of 512 a side: %v", r)
	}
	whole := manyFrames(t, 8, 3)
	for name, body := range map[string][]byte{
		"cut in a frame":    whole[:len(whole)-5],
		"no trailer":        whole[:len(whole)-1],
		"an unknown block":  append(append([]byte{}, whole[:len(whole)-1]...), 0x99, 0x3B),
		"a frame cut short": append(append([]byte{}, whole[:13+colourTable(whole[10])]...), 0x2C, 0, 0),
	} {
		if r := Picture(body); r != errPicture {
			t.Errorf("%s: %v", name, r)
		}
	}
}

// Any package in the binary may register another image decoder (a WebP one,
// say) by a blank import. The picture stays a PNG, JPG or GIF all the same:
// the sniffed type decides, not what image.DecodeConfig happens to know.
func TestPictureRefusesAFormatAnotherPackageRegisters(t *testing.T) {
	image.RegisterFormat("webp", "RIFF????WEBPVP8",
		func(io.Reader) (image.Image, error) { return image.NewRGBA(image.Rect(0, 0, 16, 16)), nil },
		func(io.Reader) (image.Config, error) {
			return image.Config{ColorModel: color.RGBAModel, Width: 16, Height: 16}, nil
		})
	webp := append([]byte("RIFF\x00\x00\x00\x00WEBPVP8 "), make([]byte, 64)...)
	if _, format, err := image.DecodeConfig(bytes.NewReader(webp)); err != nil || format != "webp" {
		t.Fatalf("the test's decoder: %q %v", format, err)
	}
	if r := Picture(webp); r != errPicture {
		t.Errorf("a registered webp: %v", r)
	}
}

// fakes is the store an Add, a List and a Delete reach, faked.
type fakes struct {
	adminsOnly, admin bool
	taken             string
	insertErr         error
	stored, unstored  []string
	inserted          []emojiModel.New
	live              map[uuid.UUID]emojiModel.Emoji
	removed           []uuid.UUID
	looked            []string
}

func useFakes(t *testing.T, f *fakes) {
	t.Helper()
	was := []any{adminsOnly, isAdmin, taken, insert, store, unstore, live, remove, named}
	adminsOnly = func(context.Context) bool { return f.adminsOnly }
	isAdmin = func(context.Context, string) bool { return f.admin }
	taken = func(_ context.Context, names []string) (string, error) {
		if slices.Contains(names, f.taken) {
			return f.taken, nil
		}
		return "", nil
	}
	insert = func(_ context.Context, e emojiModel.New, max int) error {
		if f.insertErr != nil {
			return f.insertErr
		}
		f.inserted = append(f.inserted, e)
		return nil
	}
	store = func(_ context.Context, body []byte, file string, by uuid.UUID) (attachmentBusiness.Stored, error) {
		key := by.String() + "/" + file
		f.stored = append(f.stored, key)
		return attachmentBusiness.Stored{ID: uuid.New(), ObjKey: key}, nil
	}
	unstore = func(_ context.Context, key string) error {
		f.unstored = append(f.unstored, key)
		return nil
	}
	live = func(_ context.Context, id uuid.UUID) (emojiModel.Emoji, bool, error) {
		e, ok := f.live[id]
		return e, ok, nil
	}
	remove = func(_ context.Context, id uuid.UUID) (bool, error) {
		f.removed = append(f.removed, id)
		return true, nil
	}
	named = func(_ context.Context, n string) (emojiModel.Emoji, bool, error) {
		f.looked = append(f.looked, n)
		return emojiModel.Emoji{Name: "partyparrot"}, n == "partyparrot" || n == "birb", nil
	}
	t.Cleanup(func() {
		adminsOnly = was[0].(func(context.Context) bool)
		isAdmin = was[1].(func(context.Context, string) bool)
		taken = was[2].(func(context.Context, []string) (string, error))
		insert = was[3].(func(context.Context, emojiModel.New, int) error)
		store = was[4].(func(context.Context, []byte, string, uuid.UUID) (attachmentBusiness.Stored, error))
		unstore = was[5].(func(context.Context, string) error)
		live = was[6].(func(context.Context, uuid.UUID) (emojiModel.Emoji, bool, error))
		remove = was[7].(func(context.Context, uuid.UUID) (bool, error))
		named = was[8].(func(context.Context, string) (emojiModel.Emoji, bool, error))
	})
}

// Any member adds a custom emoji, unless the admins keep that to themselves
// (chat.custom_emoji_admins_only): then a member is refused before anything
// is stored, and an admin still adds one.
func TestAdminsOnlyKeepsAddingCustomEmojiToAdmins(t *testing.T) {
	ctx := context.Background()
	maya := uuid.New()
	f := &fakes{}
	useFakes(t, f)

	got, err := Add(ctx, maya, "partyparrot", []string{"birb"}, pngOf(t, 64, 64), "birb.png")
	if err != nil || got.Name != "partyparrot" || !got.Mine || len(f.inserted) != 1 || f.inserted[0].By != maya || f.inserted[0].ObjKey != f.stored[0] {
		t.Fatalf("a member, switch off: %+v %v %+v", got, err, f.inserted)
	}

	f.adminsOnly = true
	if _, err := Add(ctx, maya, "another", nil, pngOf(t, 64, 64), "a.png"); err != errAdminsOnly {
		t.Fatalf("a member, admins only: %v", err)
	}
	if len(f.stored) != 1 || len(f.inserted) != 1 {
		t.Fatalf("a refused add stored or wrote: %v %v", f.stored, f.inserted)
	}
	if MayAdd(ctx, maya) {
		t.Fatal("MayAdd says yes to a member with admins only")
	}

	f.admin = true
	if _, err := Add(ctx, maya, "another", nil, pngOf(t, 64, 64), "a.png"); err != nil || len(f.inserted) != 2 {
		t.Fatalf("an admin, admins only: %v", err)
	}
}

// A taken name costs no upload; a name taken between the read and the write
// (another add at once) takes the stored picture back.
func TestATakenNameStoresNothingAndALostRaceTakesThePictureBack(t *testing.T) {
	ctx := context.Background()
	f := &fakes{taken: "birb"}
	useFakes(t, f)
	if _, err := Add(ctx, uuid.New(), "partyparrot", []string{"birb"}, pngOf(t, 8, 8), "p.png"); status(err.(*Refusal)) != http.StatusConflict || len(f.stored) != 0 {
		t.Fatalf("taken alias: %v, stored %v", err, f.stored)
	}

	f.taken, f.insertErr = "", emojiModel.ErrTaken
	if _, err := Add(ctx, uuid.New(), "partyparrot", nil, pngOf(t, 8, 8), "p.png"); status(err.(*Refusal)) != http.StatusConflict {
		t.Fatalf("lost race: %v", err)
	}
	if len(f.stored) != 1 || !slices.Equal(f.unstored, f.stored) {
		t.Fatalf("stored %v, took back %v", f.stored, f.unstored)
	}

	f.insertErr = emojiModel.ErrFull
	if _, err := Add(ctx, uuid.New(), "one-more", nil, pngOf(t, 8, 8), "p.png"); err != errFull || len(f.unstored) != 2 {
		t.Fatalf("full: %v, took back %v", err, f.unstored)
	}

	f.insertErr = errors.New("db down")
	_, err := Add(ctx, uuid.New(), "one-more", nil, pngOf(t, 8, 8), "p.png")
	if _, refused := AsRefusal(err); err == nil || refused || len(f.unstored) != 3 {
		t.Fatalf("a fault: %v, took back %v", err, f.unstored)
	}
}

// Whoever added an emoji deletes it, and so does a workspace admin; anyone
// else is refused and nothing changes. A deleted one is not there.
func TestOnlyItsAdderOrAnAdminDeletesACustomEmoji(t *testing.T) {
	ctx := context.Background()
	maya, jonas, id := uuid.New(), uuid.New(), uuid.New()
	f := &fakes{live: map[uuid.UUID]emojiModel.Emoji{id: {ID: id, Name: "partyparrot", CreatedBy: maya, CreatedAt: time.Now()}}}
	useFakes(t, f)

	if err := Delete(ctx, jonas, id); err != errNotYours || len(f.removed) != 0 {
		t.Fatalf("someone else: %v, removed %v", err, f.removed)
	}
	f.admin = true
	if err := Delete(ctx, jonas, id); err != nil || len(f.removed) != 1 {
		t.Fatalf("an admin: %v", err)
	}
	f.admin = false
	if err := Delete(ctx, maya, id); err != nil || len(f.removed) != 2 {
		t.Fatalf("its adder: %v", err)
	}
	if err := Delete(ctx, maya, uuid.New()); err != errNotThere {
		t.Fatalf("not there: %v", err)
	}
}

// Resolve and PictureKey never look up a standard emoji (or a shape no
// custom emoji has): ":smile:" is never anyone's own.
func TestResolveLooksUpOnlyWhatCouldBeACustomEmoji(t *testing.T) {
	ctx := context.Background()
	f := &fakes{}
	useFakes(t, f)
	for _, id := range []string{"smile", "+1", "a:b", "<x>"} {
		if n, ok, err := Resolve(ctx, id); ok || n != "" || err != nil {
			t.Errorf("%s: %q %v %v", id, n, ok, err)
		}
		if key, err := PictureKey(ctx, id); key != "" || err != nil {
			t.Errorf("picture %s: %q %v", id, key, err)
		}
	}
	if len(f.looked) != 0 {
		t.Fatalf("looked up %v", f.looked)
	}
	if n, ok, _ := Resolve(ctx, "birb"); !ok || n != "partyparrot" {
		t.Fatalf("an alias: %q %v", n, ok)
	}
	if _, ok, _ := Resolve(ctx, "nobody"); ok {
		t.Fatal("no such emoji")
	}
}
