package helpers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// BH1-C1 (V-1485): every JSON answer goes through WriteJSON, the one place that
// sends a nil list as [] and strips error values, and every stream frame through
// WriteSSEFrame, which walks it the same way (V-1511). A handler that encodes its
// own skips the walk. This finds the ways round them in the server's request
// code: json.NewEncoder(w).Encode(...) (chained, or through a variable), and
// w.Write, fmt.Fprint/Fprintf/Fprintln(w, ...) or io.WriteString(w, ...) of
// anything holding a json.Marshal result (b, string(b), "data: "+string(b)),
// where w is the function's http.ResponseWriter (closures included). A marshal
// of EmptyListsInResponse(...) has been walked, so it doesn't count. go/parser
// only, no type check.
//
// jsonAnswerBypasses are the answers written round WriteJSON today, each with
// why. A new one fails: write it with WriteJSON instead. An entry's reason
// starts with its class, one of jsonAnswerBypassClasses (BUGHUNT-LEAD-2, 24 Nov
// 2026); no other reason is taken.
var jsonAnswerBypasses = map[string]string{
	"controllers/MCP/oauth/oauthController.go":   "protocol: writeOAuth, RFC 8414/7591 bodies for MCP clients",
	"controllers/Scim/scimUserController.go":     "protocol: writeSCIM, RFC 7644 bodies; to SCIM null and [] are the same state (RFC 7643 2.5)",
	"controllers/Settings/settingsController.go": "download: ExportEvidencePack and ExportAuditLog (its entries already NonNil)",
	"controllers/AI/memoryController.go":         "download: AIActivityProof, indented on purpose",
}

// jsonAnswerBypassClasses are the only reasons an answer may be written round
// WriteJSON.
var jsonAnswerBypassClasses = map[string]string{
	"protocol:": "a body whose shape an RFC fixes, sent with that RFC's own Content-Type",
	"download:": "a JSON file sent as an attachment, which a person opens and the web never reads as a list",
}

// jsonAnswerTrees are the server's request code; tests/ and other-services/
// (own modules and processes) are not.
var jsonAnswerTrees = []string{"business", "cmd", "controllers", "helpers", "middleware", "router"}

func TestEveryJSONAnswerGoesThroughWriteJSON(t *testing.T) {
	found := jsonAnswersRoundWriteJSON(t, "..")
	var fresh []string
	for file, at := range found {
		if _, ok := jsonAnswerBypasses[file]; !ok {
			fresh = append(fresh, strings.Join(at, ", "))
		}
	}
	sort.Strings(fresh)
	for _, at := range fresh {
		t.Errorf("an answer written round helpers.WriteJSON, or a stream frame round helpers.WriteSSEFrame (its nil lists go out as null): %s", at)
	}
	for file, why := range jsonAnswerBypasses {
		if _, ok := found[file]; !ok {
			t.Errorf("%s no longer writes round WriteJSON: take it off jsonAnswerBypasses", file)
		}
		class, _, _ := strings.Cut(why, " ")
		if _, ok := jsonAnswerBypassClasses[class]; !ok {
			t.Errorf("%s: its reason %q isn't one of jsonAnswerBypassClasses (protocol:, download:)", file, why)
		}
	}
}

// jsonAnswersRoundWriteJSON is, per file under root, where a JSON answer is
// written round WriteJSON.
func jsonAnswersRoundWriteJSON(t *testing.T, root string) map[string][]string {
	t.Helper()
	found := map[string][]string{}
	for _, tree := range jsonAnswerTrees {
		err := filepath.WalkDir(filepath.Join(root, tree), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, 0)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(root, path)
			rel = filepath.ToSlash(rel)
			for _, decl := range f.Decls {
				fd, ok := decl.(*ast.FuncDecl)
				if !ok || fd.Body == nil || (rel == "helpers/helpers.go" && fd.Name.Name == "WriteJSON") {
					continue
				}
				for _, pos := range answersRound(fd.Type, fd.Body, nil) {
					found[rel] = append(found[rel], fset.Position(pos).String())
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("reading %s: %v", tree, err)
		}
	}
	return found
}

// answersRound is where body (of a function of type ft, inside functions whose
// ResponseWriters are outer) writes a JSON answer round WriteJSON.
func answersRound(ft *ast.FuncType, body *ast.BlockStmt, outer map[string]bool) []token.Pos {
	writers := map[string]bool{}
	for name := range outer {
		writers[name] = true
	}
	for _, p := range ft.Params.List {
		if s, ok := p.Type.(*ast.SelectorExpr); ok && s.Sel.Name == "ResponseWriter" {
			for _, n := range p.Names {
				writers[n.Name] = true
			}
		}
	}
	encoders, marshalled := map[string]bool{}, map[string]bool{}
	var at []token.Pos
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			at = append(at, answersRound(x.Type, x.Body, writers)...)
			return false
		case *ast.AssignStmt:
			if len(x.Rhs) != 1 {
				return true
			}
			call, ok := x.Rhs[0].(*ast.CallExpr)
			if !ok {
				return true
			}
			id, ok := x.Lhs[0].(*ast.Ident)
			if !ok {
				return true
			}
			switch callName(call.Fun) {
			case "json.Marshal", "json.MarshalIndent":
				if !marshalsWalked(call) {
					marshalled[id.Name] = true
				}
			case "json.NewEncoder":
				if len(call.Args) == 1 && isWriter(call.Args[0], writers) {
					encoders[id.Name] = true
				}
			}
		case *ast.CallExpr:
			switch callName(x.Fun) {
			case "fmt.Fprint", "fmt.Fprintf", "fmt.Fprintln", "io.WriteString":
				if len(x.Args) > 1 && isWriter(x.Args[0], writers) && holdsMarshalled(x.Args[1:], marshalled) {
					at = append(at, x.Pos())
				}
				return true
			}
			s, ok := x.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			switch s.Sel.Name {
			case "Encode":
				if inner, ok := s.X.(*ast.CallExpr); ok && callName(inner.Fun) == "json.NewEncoder" && len(inner.Args) == 1 && isWriter(inner.Args[0], writers) {
					at = append(at, x.Pos())
				} else if id, ok := s.X.(*ast.Ident); ok && encoders[id.Name] {
					at = append(at, x.Pos())
				}
			case "Write":
				if len(x.Args) == 1 && isWriter(s.X, writers) && holdsMarshalled(x.Args, marshalled) {
					at = append(at, x.Pos())
				}
			}
		}
		return true
	})
	return at
}

func isWriter(e ast.Expr, writers map[string]bool) bool {
	id, ok := e.(*ast.Ident)
	return ok && writers[id.Name]
}

// marshalsWalked is whether call marshals EmptyListsInResponse(...): bytes the
// walk has already seen.
func marshalsWalked(call *ast.CallExpr) bool {
	if len(call.Args) != 1 {
		return false
	}
	inner, ok := call.Args[0].(*ast.CallExpr)
	if !ok {
		return false
	}
	name := callName(inner.Fun)
	return name == "EmptyListsInResponse" || name == "helpers.EmptyListsInResponse"
}

// holdsMarshalled is whether any of args holds a json.Marshal result: the bytes
// themselves, string(b), or a frame built round them.
func holdsMarshalled(args []ast.Expr, marshalled map[string]bool) bool {
	found := false
	for _, a := range args {
		ast.Inspect(a, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && marshalled[id.Name] {
				found = true
			}
			return !found
		})
	}
	return found
}

// The scan sees a stream frame written round WriteSSEFrame in each form a
// handler writes one (V-1511), and passes a marshal the walk has seen and a
// write that isn't JSON.
func TestTheAnswerScanFindsAFrameWrittenRoundTheHelper(t *testing.T) {
	src := `package x
func fprintf(w http.ResponseWriter, v any) { b, _ := json.Marshal(v); fmt.Fprintf(w, "data: %s\n\n", string(b)) }
func fprint(w http.ResponseWriter, v any) { b, _ := json.Marshal(v); fmt.Fprint(w, "data: "+string(b)+"\n\n") }
func writeString(w http.ResponseWriter, v any) { b, _ := json.Marshal(v); io.WriteString(w, "data: "+string(b)+"\n\n") }
func write(w http.ResponseWriter, v any) { b, _ := json.Marshal(v); w.Write(append([]byte("data: "), b...)) }
func closure(w http.ResponseWriter, v any) { send := func() { b, _ := json.Marshal(v); fmt.Fprintln(w, string(b)) }; send() }
func walked(w http.ResponseWriter, v any) { b, _ := json.Marshal(helpers.EmptyListsInResponse(v)); fmt.Fprintf(w, "data: %s\n\n", b) }
func notJSON(w http.ResponseWriter, line string) { fmt.Fprint(w, line); io.WriteString(w, ": ping\n\n") }
`
	f, err := parser.ParseFile(token.NewFileSet(), "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"fprintf": 1, "fprint": 1, "writeString": 1, "write": 1, "closure": 1, "walked": 0, "notJSON": 0}
	for _, decl := range f.Decls {
		fd := decl.(*ast.FuncDecl)
		if got := len(answersRound(fd.Type, fd.Body, nil)); got != want[fd.Name.Name] {
			t.Errorf("%s: the scan finds %d writes round the helpers, want %d", fd.Name.Name, got, want[fd.Name.Name])
		}
	}
}
