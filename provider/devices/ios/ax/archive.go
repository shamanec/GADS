/*
 * This file is part of GADS.
 *
 * Copyright (c) 2022-2025 Nikola Shabanov
 *
 * This source code is licensed under the GNU Affero General Public License v3.0.
 * You may obtain a copy of the license at https://www.gnu.org/licenses/agpl-3.0.html
 *
 * The accessibility tree protocol and its parsing are ported from iphone-cli
 * (https://github.com/HyunSeob/iphone-cli), Copyright (c) 2026 HyunSeob, MIT License.
 */

package ax

import (
	"bytes"
	"fmt"
	"math"

	"howett.net/plist"
)

const (
	// decodeBudget caps how many archived objects a single archive may unfold into.
	// A tree dump needs a few thousand - the cap stops an archive whose objects point
	// at each other in many ways from being unfolded forever.
	decodeBudget = 400_000
	// maxDecodeDepth caps how deep archived objects may nest.
	maxDecodeDepth = 200
	// maxArchiveLayers caps how many archives may be wrapped inside each other.
	maxArchiveLayers = 4
)

// archivedObject is an instance of a class the decoder has no special handling for,
// kept as its class name and fields so nothing is lost.
type archivedObject struct {
	class  string
	fields map[string]any
}

// decodeArchive reads a binary plist written by NSKeyedArchiver and returns its root
// object as a plain value tree. An archive is a flat `$objects` table whose entries
// point at each other with UIDs - decoding follows those references.
//
// The values in the tree are:
//   - nil, bool, int64, uint64, float64, string, []byte
//   - []any for arrays and sets
//   - map[string]any for dictionaries, with number keys turned into their decimal string
//   - archivedObject for an instance of any other class
//
// Unlike the go-ios unarchiver this does not need to know the archived classes, which
// the accessibility payloads require: they are built from private AXP* classes.
func decodeArchive(archiveBytes []byte) (any, error) {
	var archive map[string]any
	if _, err := plist.Unmarshal(archiveBytes, &archive); err != nil {
		return nil, fmt.Errorf("not a plist - %w", err)
	}
	objects, ok := archive["$objects"].([]any)
	if !ok {
		return nil, fmt.Errorf("archive has no $objects")
	}
	top, ok := archive["$top"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("archive has no $top")
	}
	root, ok := top["root"]
	if !ok {
		return nil, fmt.Errorf("archive has no root object")
	}
	resolver := &archiveResolver{
		objects: objects,
		active:  make([]bool, len(objects)),
		budget:  decodeBudget,
	}
	return resolver.value(root)
}

// decodeArchiveLayers decodes an archive and keeps unwrapping while the result is
// itself an archive. A tree payload is an archived NSData holding another archive.
func decodeArchiveLayers(archiveBytes []byte) (any, error) {
	current, err := decodeArchive(archiveBytes)
	if err != nil {
		return nil, err
	}
	for range maxArchiveLayers {
		innerBytes, ok := current.([]byte)
		if !ok || !looksLikeArchive(innerBytes) {
			return current, nil
		}
		current, err = decodeArchive(innerBytes)
		if err != nil {
			return nil, fmt.Errorf("nested archive - %w", err)
		}
	}
	return nil, fmt.Errorf("too many nested archive layers")
}

func looksLikeArchive(data []byte) bool {
	return bytes.HasPrefix(data, []byte("bplist00"))
}

type archiveResolver struct {
	objects []any
	active  []bool // objects currently being expanded, to cut reference cycles
	depth   int
	budget  int // object expansions left before giving up
}

func (r *archiveResolver) value(value any) (any, error) {
	switch typedValue := value.(type) {
	case plist.UID:
		return r.object(uint64(typedValue))
	case []any:
		return r.list(typedValue)
	case map[string]any:
		resolved := make(map[string]any, len(typedValue))
		for fieldName, fieldValue := range typedValue {
			resolvedField, err := r.value(fieldValue)
			if err != nil {
				return nil, err
			}
			resolved[fieldName] = resolvedField
		}
		return resolved, nil
	default:
		return value, nil
	}
}

func (r *archiveResolver) list(items []any) ([]any, error) {
	resolved := make([]any, 0, len(items))
	for _, item := range items {
		resolvedItem, err := r.value(item)
		if err != nil {
			return nil, err
		}
		resolved = append(resolved, resolvedItem)
	}
	return resolved, nil
}

func (r *archiveResolver) object(index uint64) (any, error) {
	// Object 0 is always the `$null` placeholder.
	if index == 0 {
		return nil, nil
	}
	if index >= uint64(len(r.objects)) {
		return nil, fmt.Errorf("archive points at missing object %d", index)
	}
	instance, ok := r.objects[index].(map[string]any)
	if !ok {
		// A primitive stored directly in the table: a string, a number, raw data.
		return r.value(r.objects[index])
	}
	classUID, hasClass := instance["$class"].(plist.UID)
	if !hasClass {
		return r.value(instance)
	}
	// A reference back to an object that is still being expanded, or one nested too
	// deep, resolves to nothing instead of recursing.
	if r.active[index] || r.depth >= maxDecodeDepth {
		return nil, nil
	}
	if r.budget == 0 {
		return nil, fmt.Errorf("archive unfolds into too many objects")
	}
	r.budget--
	r.active[index] = true
	r.depth++
	resolved, err := r.instance(instance, r.className(classUID))
	r.depth--
	r.active[index] = false
	return resolved, err
}

func (r *archiveResolver) className(classUID plist.UID) string {
	if uint64(classUID) >= uint64(len(r.objects)) {
		return ""
	}
	classInfo, _ := r.objects[classUID].(map[string]any)
	className, _ := classInfo["$classname"].(string)
	return className
}

func (r *archiveResolver) instance(instance map[string]any, className string) (any, error) {
	switch className {
	case "NSArray", "NSMutableArray", "NSSet", "NSMutableSet", "NSOrderedSet", "NSMutableOrderedSet":
		items, _ := instance["NS.objects"].([]any)
		return r.list(items)
	case "NSDictionary", "NSMutableDictionary":
		rawKeys, _ := instance["NS.keys"].([]any)
		rawValues, _ := instance["NS.objects"].([]any)
		keys, err := r.list(rawKeys)
		if err != nil {
			return nil, err
		}
		values, err := r.list(rawValues)
		if err != nil {
			return nil, err
		}
		dictionary := make(map[string]any, len(keys))
		for keyIndex, key := range keys {
			if keyIndex < len(values) {
				dictionary[fmt.Sprintf("%v", key)] = values[keyIndex]
			}
		}
		return dictionary, nil
	case "NSString", "NSMutableString":
		if text, ok := instance["NS.string"].(string); ok {
			return text, nil
		}
		if textBytes, ok := instance["NS.bytes"].([]byte); ok {
			return string(textBytes), nil
		}
		return "", nil
	case "NSData", "NSMutableData":
		data, _ := instance["NS.data"].([]byte)
		return data, nil
	default:
		fields := make(map[string]any, len(instance))
		for fieldName, fieldValue := range instance {
			if fieldName == "$class" {
				continue
			}
			resolvedField, err := r.value(fieldValue)
			if err != nil {
				return nil, err
			}
			fields[fieldName] = resolvedField
		}
		return archivedObject{class: className, fields: fields}, nil
	}
}

// field returns a field of an archived object or the value under a key of a dictionary.
func field(value any, name string) any {
	switch typedValue := value.(type) {
	case archivedObject:
		return typedValue.fields[name]
	case map[string]any:
		return typedValue[name]
	}
	return nil
}

func asInt64(value any) (int64, bool) {
	switch typedValue := value.(type) {
	case int64:
		return typedValue, true
	case uint64:
		if typedValue > 1<<63-1 {
			return 0, false
		}
		return int64(typedValue), true
	case bool:
		if typedValue {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

func asUint64(value any) (uint64, bool) {
	switch typedValue := value.(type) {
	case uint64:
		return typedValue, true
	case int64:
		// Trait bits and object ids are 64 bit patterns - a negative number is the
		// same pattern read as signed.
		return uint64(typedValue), true
	case bool:
		if typedValue {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}

// plainText returns the text of a string or of an attributed string.
func plainText(value any) (string, bool) {
	switch typedValue := value.(type) {
	case string:
		return typedValue, true
	case archivedObject:
		// NSAttributedString, NSMutableAttributedString and the AX variants all keep
		// their characters in the NSString field.
		if text, ok := typedValue.fields["NSString"]; ok {
			return plainText(text)
		}
	}
	return "", false
}

// jsonValue turns a decoded value into something encoding/json can write, for the raw
// attribute output: archived objects become maps with a `$class`, raw bytes their length.
func jsonValue(value any) any {
	switch typedValue := value.(type) {
	case archivedObject:
		object := make(map[string]any, len(typedValue.fields)+1)
		object["$class"] = typedValue.class
		for fieldName, fieldValue := range typedValue.fields {
			object[fieldName] = jsonValue(fieldValue)
		}
		return object
	case map[string]any:
		dictionary := make(map[string]any, len(typedValue))
		for key, dictionaryValue := range typedValue {
			dictionary[key] = jsonValue(dictionaryValue)
		}
		return dictionary
	case []any:
		items := make([]any, len(typedValue))
		for itemIndex, item := range typedValue {
			items[itemIndex] = jsonValue(item)
		}
		return items
	case []byte:
		return map[string]any{"$data_bytes": len(typedValue)}
	case float64:
		// NaN and the infinities cannot be written as JSON numbers.
		if math.IsNaN(typedValue) || math.IsInf(typedValue, 0) {
			return fmt.Sprintf("%v", typedValue)
		}
		return typedValue
	case nil, bool, int64, uint64, string:
		return typedValue
	default:
		return fmt.Sprintf("%v", typedValue)
	}
}
