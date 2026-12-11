package domain

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// pagedChannelList matches the root of the paged channel-list query: every
// channel the reader may see, or their own, in graph order, one page of it.
// The channel browser's Discover list (by name, orderasc) is a different list.
var pagedChannelList = regexp.MustCompile(`channelInfo\(func: [^,()]+(\([^()]*\))?, first: %[vd], offset: %[vd]\)`)

func packageSources(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out[f] = string(src)
	}
	return out
}

// TestChannelListsAreOneQuery: the sidebar, the channel browser, the archive
// and search all list channels with one query, written once (ChannelList).
// Six near-copies of it drifted apart: one searched archived channels, one
// gave admins a flag, one ran a regexp that matched every name.
func TestChannelListsAreOneQuery(t *testing.T) {
	var where []string
	for f, src := range packageSources(t) {
		for range pagedChannelList.FindAllStringIndex(src, -1) {
			where = append(where, f)
		}
	}
	if len(where) != 1 {
		t.Fatalf("the paged channel-list query is written %d times (%v); want once, in ChannelList", len(where), where)
	}
}

// TestAnEmptySearchBuildsNoRegexp: a channel list asked for no search text
// filters by no regexp. regexp(ch_name, /.*.*/i) matched every name, after
// reading every channel's name. Every regexp on ch_name in a function that
// writes the paged channel-list query sits under an `if <text> != ""`.
func TestAnEmptySearchBuildsNoRegexp(t *testing.T) {
	fset := token.NewFileSet()
	lists, unguarded := 0, []string{}
	for f, src := range packageSources(t) {
		file, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil || !pagedChannelList.MatchString(src[fset.Position(fn.Pos()).Offset:fset.Position(fn.End()).Offset]) {
				continue
			}
			lists++
			var stack []ast.Node
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if n == nil {
					stack = stack[:len(stack)-1]
					return true
				}
				stack = append(stack, n)
				if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(lit.Value, "regexp(ch_name") && !underNonEmptyGuard(stack) {
					unguarded = append(unguarded, fn.Name.Name+" "+fset.Position(lit.Pos()).String())
				}
				return true
			})
		}
	}
	if lists == 0 {
		t.Fatal("no function writes the paged channel-list query; has it moved?")
	}
	if len(unguarded) > 0 {
		t.Fatalf("%d channel lists filter by regexp(ch_name) even with no search text: %v", len(unguarded), unguarded)
	}
}

// TestChannelListQueryShape: every (scope, state) pair asks Dgraph for the
// same set the old list functions did. Their filters are copied below as
// they stood in channelDomain.go at bfb21ba62 (search "ab"), and the rows
// set must carry each one exactly, its liveness filter (archiving is a
// channel's soft delete, so ch_deleted_at is that filter) included. Mine
// and Any has no old function and no caller: like Visible and Any, it
// filters on no state. Also: the latest post is a live one, the admin flag
// is only for the archive, and the page and the count read the one set.
func TestChannelListQueryShape(t *testing.T) {
	const visible = `var(func: has(ch_name)) @filter(%s) {
		rows as uid
	}`
	const mine = `var(func: uid($user_id)) {
		rows as user_channels @filter(%s)
	}`
	for _, c := range []struct {
		o          ListOptions
		root, old  string // old: the old function's filter, verbatim
		deletedAts int    // how often the query names ch_deleted_at in a filter
		admin      bool
	}{
		// GetArchivedChannelListWithLatestPostWithUserIdAndSearchText, :808.
		{ListOptions{Scope: ListVisible, State: ListArchived, Search: "ab"}, visible,
			`(uid_in(~user_channels, $user_id) OR not eq(ch_private, true)) AND regexp(ch_name,  /.*ab.*/i) AND gt(ch_deleted_at, "1970-01-01T00:00:00Z")`, 1, true},
		// GetAllActiveChannelListWithLatestPost, :867.
		{ListOptions{Scope: ListVisible, State: ListActive}, visible,
			`(uid_in(~user_channels, $user_id) OR not eq(ch_private, true)) AND not gt(ch_deleted_at, "1970-01-01T00:00:00Z")`, 1, false},
		// GetActiveChannelListWithLatestPostWithUserIdAndSearchText, :923.
		{ListOptions{Scope: ListVisible, State: ListActive, Search: "ab"}, visible,
			`(uid_in(~user_channels, $user_id) OR not eq(ch_private, true)) AND regexp(ch_name,  /.*ab.*/i) AND not gt(ch_deleted_at, "1970-01-01T00:00:00Z")`, 1, false},
		// GetChannelListWithLatestPostWithUserIdAndSearchText, :980.
		{ListOptions{Scope: ListVisible, State: ListAny, Search: "ab"}, visible,
			`(uid_in(~user_channels, $user_id) OR not eq(ch_private, true)) AND regexp(ch_name,  /.*ab.*/i)`, 0, false},
		// GetUserArchivedChannelListWithLatestPost, :1041.
		{ListOptions{Scope: ListMine, State: ListArchived}, mine,
			`has(ch_uuid) AND gt(ch_deleted_at, "1970-01-01T00:00:00Z")`, 1, true},
		// GetUserActiveChannelListWithLatestPost, :1103.
		{ListOptions{Scope: ListMine, State: ListActive}, mine,
			`has(ch_uuid) AND not gt(ch_deleted_at, "1970-01-01T00:00:00Z")`, 1, false},
		// No old function.
		{ListOptions{Scope: ListMine, State: ListAny}, mine, `has(ch_uuid)`, 0, false},
	} {
		c.o.Page, c.o.Size = 2, 20
		q := channelListQuery(c.o)
		name := fmt.Sprintf("%+v", c.o)
		// The one difference: the old text wrote two spaces after "ch_name,".
		want := fmt.Sprintf(c.root, strings.ReplaceAll(c.old, "ch_name,  /", "ch_name, /"))
		if !strings.Contains(q, want) {
			t.Errorf("%s: want the old function's set\n%s\nin\n%s", name, want, q)
		}
		if got := strings.Count(q, "(ch_deleted_at, "); got != c.deletedAts {
			t.Errorf("%s: ch_deleted_at filtered %d times, want %d:\n%s", name, got, c.deletedAts, q)
		}
		if !strings.Contains(q, `ch_posts @filter(not gt(post_deleted_at, "1970-01-01T00:00:00Z")) (orderdesc: post_created_at, first: 1) {`) {
			t.Errorf("%s: want the latest live post:\n%s", name, q)
		}
		if got := strings.Contains(q, "ch_is_admin: count(ch_moderators @filter(uid($user_id)))"); got != c.admin {
			t.Errorf("%s: ch_is_admin %v, want %v", name, got, c.admin)
		}
		if !strings.Contains(q, "channelInfo(func: uid(rows), first: 20, offset: 40)") || !strings.Contains(q, "var(func: uid(rows)) {\n\t\ttotalCountVar as count(uid)") {
			t.Errorf("%s: want the page and the count to read the one set rows:\n%s", name, q)
		}
	}
}

// underNonEmptyGuard: the innermost node sits in the body of an
// `if x != ""` (or `"" != x`).
func underNonEmptyGuard(stack []ast.Node) bool {
	for i := 0; i+1 < len(stack); i++ {
		ifs, ok := stack[i].(*ast.IfStmt)
		if !ok || stack[i+1] != ifs.Body {
			continue
		}
		if b, ok := ifs.Cond.(*ast.BinaryExpr); ok && b.Op == token.NEQ && (isEmptyString(b.X) || isEmptyString(b.Y)) {
			return true
		}
	}
	return false
}

func isEmptyString(e ast.Expr) bool {
	lit, ok := e.(*ast.BasicLit)
	return ok && lit.Kind == token.STRING && (lit.Value == `""` || lit.Value == "``")
}
