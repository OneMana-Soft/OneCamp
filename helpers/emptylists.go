package helpers

import (
	"encoding"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
)

// EmptyListsInResponse is data with every nil list in it answered as an empty
// one: a nil slice as [] and a nil map as {}, never null (V-52, V-1485).
//
// A client reads null for "not read yet": V-51's project with no milestones drew
// its loading rows for ever, because Milestone.List answered a nil slice, and
// V-1459's table Share panel crashed on a struct's nil editors. Answers build
// their lists the same way everywhere (rows appended to a nil slice, a reader's
// "nothing" as nil), in envelopes and in the structs inside them. WriteJSON runs
// every answer through this, and every live message goes through it in
// business/Mqtt publishTo, so the class is closed for every handler at once,
// including ones not yet written.
//
// It walks the whole value as encoding/json will: map envelopes, structs (the
// fields json writes), pointers, interfaces, slices and arrays, at any depth.
// Left as they are:
//   - a field with omitempty or omitzero (json leaves a nil one out); a list
//     whose null means "does not apply" (a burndown's point series in a
//     project in hours) is tagged omitzero, so it stays out of the answer
//     rather than reading as an empty list;
//   - []byte and json.RawMessage, and any type that writes itself
//     (json.Marshaler or encoding.TextMarshaler);
//   - nil pointers, and an untyped nil, which an answer uses for "none" of one
//     thing ("data": nil);
//   - a nil envelope (Envolope or map[string]interface{}): an object, not a list;
//   - a field of an embedded struct whose type isn't exported (reflect can't set it).
//
// The input is never changed: what changes is copied, and only that (a struct,
// map, slice or pointer is copied when something below it is). Which types can
// hold a list at all is worked out once per type and kept, so a payload whose
// types can't (a table bundle's rows) is not walked.
func EmptyListsInResponse(data interface{}) interface{} {
	if data == nil {
		return nil
	}
	if out, changed := emptyLists(reflect.ValueOf(data), 0); changed {
		return out.Interface()
	}
	return data
}

var (
	jsonMarshalerType = reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	textMarshalerType = reflect.TypeOf((*encoding.TextMarshaler)(nil)).Elem()
	envelopeType      = reflect.TypeOf(Envolope(nil))
	objectMapType     = reflect.TypeOf(map[string]interface{}(nil))
)

// maxListDepth stops the walk where encoding/json starts looking for a cycle: a
// value that deep is left to json, which answers a cycle with an error, where an
// endless walk would overflow the stack.
const maxListDepth = 1000

// writesItself: json asks t (or *t) to marshal itself, so its fields are its own.
func writesItself(t reflect.Type) bool {
	if t.Implements(jsonMarshalerType) || t.Implements(textMarshalerType) {
		return true
	}
	if t.Kind() != reflect.Pointer {
		p := reflect.PointerTo(t)
		return p.Implements(jsonMarshalerType) || p.Implements(textMarshalerType)
	}
	return false
}

// isList: a nil t goes on the wire as [] or {}.
func isList(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Slice:
		if t.Elem().Kind() == reflect.Uint8 { // []byte, json.RawMessage
			return false
		}
	case reflect.Map:
		if t == envelopeType || t == objectMapType {
			return false
		}
	default:
		return false
	}
	return !writesItself(t)
}

// wireField is a struct field json writes, as the walk needs it.
type wireField struct {
	index int
	list  bool // a nil value goes as [] or {}
	omit  bool // omitempty or omitzero: a nil value is left out
	deep  bool // its value can hold a nil list below it
}

// listInfo is what the walk knows of a type.
type listInfo struct {
	holds  bool // a value of the type can hold a nil list the wire would show as null
	fields []wireField
}

var listInfos sync.Map // reflect.Type -> *listInfo

// listInfoOf is t's listInfo, worked out once.
func listInfoOf(t reflect.Type) *listInfo {
	if in, ok := listInfos.Load(t); ok {
		return in.(*listInfo)
	}
	in := &listInfo{holds: holdsList(t, map[reflect.Type]bool{})}
	if in.holds && t.Kind() == reflect.Struct {
		for i := 0; i < t.NumField(); i++ {
			f, ok := fieldOnWire(t.Field(i))
			if !ok {
				continue
			}
			f.index = i
			f.deep = holdsList(t.Field(i).Type, map[reflect.Type]bool{})
			if f.list || f.deep {
				in.fields = append(in.fields, f)
			}
		}
	}
	actual, _ := listInfos.LoadOrStore(t, in)
	return actual.(*listInfo)
}

// fieldOnWire is sf as json writes it, and whether json writes it (and the walk
// can set it) at all.
func fieldOnWire(sf reflect.StructField) (wireField, bool) {
	if !sf.IsExported() {
		return wireField{}, false
	}
	tag := sf.Tag.Get("json")
	if tag == "-" {
		return wireField{}, false
	}
	_, opts, _ := strings.Cut(tag, ",")
	opts = "," + opts + ","
	omit := strings.Contains(opts, ",omitempty,") || strings.Contains(opts, ",omitzero,")
	return wireField{list: isList(sf.Type) && !omit, omit: omit}, true
}

// holdsList: a value of t can hold, below itself, a nil list the wire would
// show as null. It searches the type graph; seen ends a cycle (a type already
// being searched is searched where it was first met).
func holdsList(t reflect.Type, seen map[reflect.Type]bool) bool {
	if seen[t] || writesItself(t) {
		return false
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Interface:
		return true // what it holds is known only from the value
	case reflect.Pointer, reflect.Array, reflect.Slice, reflect.Map:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return false
		}
		return isList(t.Elem()) || holdsList(t.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			f, ok := fieldOnWire(t.Field(i))
			if ok && (f.list || holdsList(t.Field(i).Type, seen)) {
				return true
			}
		}
	}
	return false
}

// emptyList is the empty value of list type t.
func emptyList(t reflect.Type) reflect.Value {
	if t.Kind() == reflect.Map {
		return reflect.MakeMap(t)
	}
	return reflect.MakeSlice(t, 0, 0)
}

// emptyLists is v with its nil lists made empty, and whether any was; v itself
// when none was.
func emptyLists(v reflect.Value, depth int) (reflect.Value, bool) {
	if depth > maxListDepth {
		return v, false
	}
	t := v.Type()
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v, false
		}
		inner, changed := emptyLists(v.Elem(), depth+1)
		if !changed {
			return v, false
		}
		out := reflect.New(t).Elem()
		out.Set(inner)
		return out, true
	case reflect.Pointer:
		if v.IsNil() || !listInfoOf(t).holds {
			return v, false
		}
		inner, changed := emptyLists(v.Elem(), depth+1)
		if !changed {
			return v, false
		}
		p := reflect.New(t.Elem())
		p.Elem().Set(inner)
		return p, true
	case reflect.Slice, reflect.Map:
		if v.IsNil() {
			if isList(t) {
				return emptyList(t), true
			}
			return v, false
		}
		if !listInfoOf(t).holds {
			return v, false
		}
		if v.Kind() == reflect.Map {
			return emptyListsInMap(v, depth)
		}
		return emptyListsInElems(v, depth, func() reflect.Value {
			out := reflect.MakeSlice(t, v.Len(), v.Len())
			reflect.Copy(out, v)
			return out
		})
	case reflect.Array:
		if !listInfoOf(t).holds {
			return v, false
		}
		return emptyListsInElems(v, depth, func() reflect.Value {
			out := reflect.New(t).Elem()
			out.Set(v)
			return out
		})
	case reflect.Struct:
		return emptyListsInStruct(v, depth)
	}
	return v, false
}

// emptyListsInElems is slice or array v with its elements' nil lists made
// empty, copied by fresh the first time one is.
func emptyListsInElems(v reflect.Value, depth int, fresh func() reflect.Value) (reflect.Value, bool) {
	var out reflect.Value
	for i := 0; i < v.Len(); i++ {
		e, changed := emptyLists(v.Index(i), depth+1)
		if !changed {
			continue
		}
		if !out.IsValid() {
			out = fresh()
		}
		out.Index(i).Set(e)
	}
	if !out.IsValid() {
		return v, false
	}
	return out, true
}

// emptyListsInMap is map v with its values' nil lists made empty, copied whole
// the first time one is.
func emptyListsInMap(v reflect.Value, depth int) (reflect.Value, bool) {
	var out reflect.Value
	it := v.MapRange()
	for it.Next() {
		e, changed := emptyLists(it.Value(), depth+1)
		if !changed {
			continue
		}
		if !out.IsValid() {
			out = reflect.MakeMapWithSize(v.Type(), v.Len())
			all := v.MapRange()
			for all.Next() {
				out.SetMapIndex(all.Key(), all.Value())
			}
		}
		out.SetMapIndex(it.Key(), e)
	}
	if !out.IsValid() {
		return v, false
	}
	return out, true
}

// emptyListsInStruct is struct v with the nil lists in the fields json writes
// made empty, copied the first time one is.
func emptyListsInStruct(v reflect.Value, depth int) (reflect.Value, bool) {
	in := listInfoOf(v.Type())
	if !in.holds {
		return v, false
	}
	var out reflect.Value
	for _, f := range in.fields {
		fv := v.Field(f.index)
		var next reflect.Value
		changed := false
		switch {
		case (fv.Kind() == reflect.Slice || fv.Kind() == reflect.Map) && fv.IsNil():
			if f.list {
				next, changed = emptyList(fv.Type()), true
			}
		case f.deep:
			next, changed = emptyLists(fv, depth+1)
		}
		if !changed {
			continue
		}
		if !out.IsValid() {
			out = reflect.New(v.Type()).Elem()
			out.Set(v)
		}
		out.Field(f.index).Set(next)
	}
	if !out.IsValid() {
		return v, false
	}
	return out, true
}

// NonNil is s, or an empty slice of its type when s is nil: a list that goes
// into a Postgres array as '{}', never NULL. An answer doesn't need it:
// WriteJSON sends every nil list as [] (EmptyListsInResponse).
func NonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
