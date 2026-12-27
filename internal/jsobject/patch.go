package jsobject

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"slices"
	"strconv"
	"strings"
)

// ErrPatch means that a patch does not fit the object.
var ErrPatch = errors.New("the patch does not fit the object")

// Patch changes a decoded JSON object as the PatchObject of RFC 9553 and
// JSCalendar says. Unlike a patch of JMAP, it can also change what is inside a
// list. The keys are JSON Pointers without the first slash.
func Patch(o map[string]any, patch map[string]jsontext.Value) error {
	paths := make([]string, 0, len(patch))
	for path := range patch {
		paths = append(paths, path+"/") // so that the start of another comes right before it
	}
	slices.Sort(paths)
	for i, path := range paths {
		if i > 0 && strings.HasPrefix(path, paths[i-1]) {
			return ErrPatch
		}
		path = strings.TrimSuffix(path, "/")
		var value any
		if err := json.Unmarshal(patch[path], &value); err != nil {
			return err
		}
		if !set(o, strings.Split(path, "/"), value) {
			return ErrPatch
		}
	}
	return nil
}

func set(v any, path []string, value any) bool {
	name := strings.NewReplacer("~1", "/", "~0", "~").Replace(path[0])
	last := len(path) == 1
	switch v := v.(type) {
	case map[string]any:
		switch {
		case !last:
			return set(v[name], path[1:], value)
		case value == nil:
			delete(v, name)
		default:
			v[name] = value
		}
		return true
	case []any:
		i, err := strconv.Atoi(name)
		if err != nil || i < 0 || i >= len(v) || strconv.Itoa(i) != name {
			return false
		}
		if !last {
			return set(v[i], path[1:], value)
		}
		v[i] = value
		return value != nil
	}
	return false
}
