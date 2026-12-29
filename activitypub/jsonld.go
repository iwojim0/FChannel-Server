package activitypub

import (
	"encoding/json"
)

// normalizeObjectJSON rewrites common JSON-LD forms into the struct shapes
// this codebase uses so that documents produced by standard implementations
// (Mastodon, Mitra, etc.) can be parsed by the existing structs. The
// transformation is idempotent and leaves already-normal (legacy) documents
// byte-identical.
func normalizeObjectJSON(data []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return data, nil
	}

	changed := false

	for key, raw := range fields {
		if isJSONNull(raw) {
			delete(fields, key)
			changed = true
		}
	}

	// "actor"/"attributedTo": object -> IRI string
	for _, key := range []string{"actor", "attributedTo"} {
		if raw, ok := fields[key]; ok {
			var plain string
			if err := json.Unmarshal(raw, &plain); err == nil {
				continue
			}

			if iri, isIRI := extractIRI(raw); isIRI {
				replacement, _ := json.Marshal(iri)
				fields[key] = replacement
				changed = true
			}
		}
	}

	// "object"/"preview"/"replies": IRI string -> object with id
	for _, key := range []string{"object", "preview", "replies"} {
		if raw, ok := fields[key]; ok {
			var s string
			if err := json.Unmarshal(raw, &s); err == nil {
				replacement, _ := json.Marshal(map[string]string{"id": s})
				fields[key] = replacement
				changed = true
			}
		}
	}

	// "inReplyTo": string -> [{id}], object -> [object]
	if raw, ok := fields["inReplyTo"]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			replacement, _ := json.Marshal([]map[string]string{{"id": s}})
			fields["inReplyTo"] = replacement
			changed = true
		} else {
			var single map[string]json.RawMessage
			if err := json.Unmarshal(raw, &single); err == nil {
				replacement, _ := json.Marshal([]map[string]json.RawMessage{single})
				fields["inReplyTo"] = replacement
				changed = true
			}
		}
	}

	// "url"/"attachment": string -> [{...}] arrays
	if raw, ok := fields["url"]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			replacement, _ := json.Marshal([]map[string]string{{"href": s}})
			fields["url"] = replacement
			changed = true
		}
	}

	if raw, ok := fields["attachment"]; ok {
		if normalized, isChanged := normalizeAttachmentJSON(raw); isChanged {
			fields["attachment"] = normalized
			changed = true
		}
	}

	if raw, ok := fields["preview"]; ok {
		var entry map[string]json.RawMessage
		if err := json.Unmarshal(raw, &entry); err == nil {
			if normalizeMediaFields(entry) {
				fields["preview"], _ = json.Marshal(entry)
				changed = true
			}
		}
	}

	// "to"/"cc"/"bcc"/"bto": single string -> array of strings
	for _, key := range []string{"to", "cc", "bcc", "bto"} {
		if raw, ok := fields[key]; ok {
			var s string
			if err := json.Unmarshal(raw, &s); err == nil {
				replacement, _ := json.Marshal([]string{s})
				fields[key] = replacement
				changed = true
			}
		}
	}

	// "audience": array -> first entry as string
	if raw, ok := fields["audience"]; ok {
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err == nil {
			for _, item := range arr {
				if iri, isIRI := extractIRI(item); isIRI {
					replacement, _ := json.Marshal(iri)
					fields["audience"] = replacement
					changed = true
					break
				}
			}
		}
	}

	// "icon"/"image": object/array -> href string
	for _, key := range []string{"icon", "image"} {
		if raw, ok := fields[key]; ok {
			var s string
			if err := json.Unmarshal(raw, &s); err == nil {
				continue
			}
			if href, isHref := extractHref(raw); isHref {
				replacement, _ := json.Marshal(href)
				fields[key] = replacement
				changed = true
			}
		}
	}

	// "tag": string -> [{name}]
	if raw, ok := fields["tag"]; ok {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			replacement, _ := json.Marshal([]map[string]string{{"name": s}})
			fields["tag"] = replacement
			changed = true
		}
	}

	if !changed {
		return data, nil
	}

	out, err := json.Marshal(fields)
	if err != nil {
		return data, nil
	}
	return out, nil
}

// extractIRI resolves a value that is either an IRI string or an object with
// an "id" property to the IRI string.
func extractIRI(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s, true
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err == nil {
		if idRaw, ok := obj["id"]; ok {
			var id string
			if err := json.Unmarshal(idRaw, &id); err == nil {
				return id, true
			}
		}
	}

	return "", false
}

// extractHref resolves icon/image style objects ({"href":...} or
// {"url": "..." | [{"href":...}]}) to a plain href string.
func extractHref(raw json.RawMessage) (string, bool) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
			return extractHref(arr[0])
		}
		return "", false
	}

	if hrefRaw, ok := obj["href"]; ok {
		if href, ok := extractIRI(hrefRaw); ok {
			return href, true
		}
	}

	if urlRaw, ok := obj["url"]; ok {
		if url, ok := extractIRI(urlRaw); ok {
			return url, true
		}
		var arr []json.RawMessage
		if err := json.Unmarshal(urlRaw, &arr); err == nil && len(arr) > 0 {
			return extractHref(arr[0])
		}
	}

	return "", false
}

// normalizeAttachmentJSON accepts the attachment shapes seen in the wild - a
// bare IRI, a single document, or an array of documents - and rewrites the
// media properties this codebase cannot read. apx-based servers deliver a
// Document/Image whose IRI is "url" and whose MIME type is the camelCased
// "mediaType", while the FChannel structs read "href"/"mediatype"; a document
// rather than an array would not even unmarshal into the attachment slice.
func normalizeAttachmentJSON(raw json.RawMessage) (json.RawMessage, bool) {
	var entries []map[string]json.RawMessage
	asArray := true

	if err := json.Unmarshal(raw, &entries); err != nil {
		var single map[string]json.RawMessage

		if err := json.Unmarshal(raw, &single); err == nil {
			entries = []map[string]json.RawMessage{single}
		} else {
			var iri string
			if err := json.Unmarshal(raw, &iri); err != nil {
				return raw, false
			}

			entries = []map[string]json.RawMessage{{}}
			entries[0]["id"], _ = json.Marshal(iri)
			entries[0]["href"], _ = json.Marshal(iri)
		}

		asArray = false
	}

	changed := !asArray

	for _, entry := range entries {
		if normalizeMediaFields(entry) {
			changed = true
		}
	}

	if !changed {
		return raw, false
	}

	out, err := json.Marshal(entries)
	if err != nil {
		return raw, false
	}

	return out, true
}

// normalizeMediaFields maps the standard media vocabulary onto the properties
// FChannel stores ("url" -> "href", "mediaType" -> "mediatype") and rewrites
// "url" itself into the object form the structs expect.
func normalizeMediaFields(entry map[string]json.RawMessage) bool {
	changed := false

	if raw, ok := entry["url"]; ok {
		if href, isHref := resolveMediaHref(raw); isHref {
			if current, has := entry["href"]; !has || isEmptyJSONString(current) {
				entry["href"], _ = json.Marshal(href)
				changed = true
			}

			replacement, _ := json.Marshal([]map[string]string{{"href": href}})
			entry["url"] = replacement
			changed = true
		}
	}

	if current, has := entry["mediatype"]; !has || isEmptyJSONString(current) {
		if raw, ok := entry["mediaType"]; ok {
			var mediatype string
			if err := json.Unmarshal(raw, &mediatype); err == nil && mediatype != "" {
				entry["mediatype"], _ = json.Marshal(mediatype)
				changed = true
			}
		}
	}

	// apx serializes media attachments without an "id" at all (type, name,
	// mediaType, url), while FChannel keys its cached media rows by the
	// attachment id; without one the picture is parsed but never stored.
	if current, has := entry["id"]; !has || isEmptyJSONString(current) {
		if raw, ok := entry["href"]; ok {
			if href, isHref := resolveMediaHref(raw); isHref && href != "" {
				entry["id"], _ = json.Marshal(href)
				changed = true
			}
		}
	}

	return changed
}

// resolveMediaHref reads the IRI of a media document from any of the forms
// used in the wild: an IRI string, a {"href"/"url"/"id": ...} object, or an
// array of either.
func resolveMediaHref(raw json.RawMessage) (string, bool) {
	var iri string
	if err := json.Unmarshal(raw, &iri); err == nil {
		return iri, true
	}

	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err == nil && len(arr) > 0 {
		return resolveMediaHref(arr[0])
	}

	return extractHref(raw)
}

func isJSONNull(raw json.RawMessage) bool {
	var anyValue interface{}
	return json.Unmarshal(raw, &anyValue) == nil && anyValue == nil
}

func isEmptyJSONString(raw json.RawMessage) bool {
	var s string
	return json.Unmarshal(raw, &s) == nil && s == ""
}

// normalizeActorJSON flattens the few JSON-LD shapes that the Actor struct
// cannot hold: an "@context" array is reduced to its first string entry.
// Unlike normalizeObjectJSON it must not touch "actor" properties, since
// collections legitimately embed actor objects.
func normalizeActorJSON(data []byte) ([]byte, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return data, nil
	}

	raw, ok := fields["@context"]
	if !ok {
		return data, nil
	}

	var plain string
	if err := json.Unmarshal(raw, &plain); err == nil {
		return data, nil
	}

	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err != nil {
		return data, nil
	}

	for _, item := range arr {
		var s string
		if err := json.Unmarshal(item, &s); err == nil {
			replacement, _ := json.Marshal(s)
			fields["@context"] = replacement
			return json.Marshal(fields)
		}
	}

	delete(fields, "@context")
	return json.Marshal(fields)
}

func normalizeCollectionActorField(fields map[string]json.RawMessage) bool {
	raw, ok := fields["actor"]
	if !ok {
		return false
	}

	var iri string
	if err := json.Unmarshal(raw, &iri); err == nil {
		if iri == "" {
			delete(fields, "actor")
		} else {
			replacement, _ := json.Marshal(map[string]string{"id": iri})
			fields["actor"] = replacement
		}

		return true
	}

	var arr []json.RawMessage
	if err := json.Unmarshal(raw, &arr); err == nil {
		for _, item := range arr {
			if iri, isIRI := extractIRI(item); isIRI && iri != "" {
				replacement, _ := json.Marshal(map[string]string{"id": iri})
				fields["actor"] = replacement
				return true
			}
		}

		delete(fields, "actor")
		return true
	}

	return false
}

// normalizeCollectionJSON additionally converts string entries of
// items/orderedItems (IRI-only collection pages as served by Mastodon) into
// objects with an id.
func normalizeCollectionJSON(data []byte) ([]byte, error) {
	normalized, err := normalizeActorJSON(data)
	if err != nil {
		return data, nil
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(normalized, &fields); err != nil {
		return data, nil
	}

	changed := normalizeCollectionActorField(fields)

	for _, key := range []string{"items", "orderedItems"} {
		raw, ok := fields[key]
		if !ok {
			continue
		}

		var arr []json.RawMessage
		if err := json.Unmarshal(raw, &arr); err != nil {
			continue
		}

		var out []json.RawMessage
		changedHere := false

		for _, item := range arr {
			if isJSONNull(item) {
				changedHere = true
				continue
			}

			var s string
			if err := json.Unmarshal(item, &s); err == nil {
				obj, _ := json.Marshal(map[string]string{"id": s})
				out = append(out, obj)
				changed = true
				changedHere = true
				continue
			}

			out = append(out, item)
		}

		if changedHere {
			changed = true
			replacement, _ := json.Marshal(out)
			fields[key] = replacement
		}
	}

	if !changed {
		return normalized, nil
	}

	return json.Marshal(fields)
}

type actorAlias Actor

func (actor *Actor) UnmarshalJSON(data []byte) error {
	normalized, err := normalizeActorJSON(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(normalized, (*actorAlias)(actor))
}

type collectionAlias Collection

func (coll *Collection) UnmarshalJSON(data []byte) error {
	normalized, err := normalizeCollectionJSON(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(normalized, (*collectionAlias)(coll))
}

type objectBaseAlias ObjectBase

func (obj *ObjectBase) UnmarshalJSON(data []byte) error {
	normalized, err := normalizeObjectJSON(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(normalized, (*objectBaseAlias)(obj))
}

type nestedObjectBaseAlias NestedObjectBase

func (obj *NestedObjectBase) UnmarshalJSON(data []byte) error {
	normalized, err := normalizeObjectJSON(data)
	if err != nil {
		return err
	}
	return json.Unmarshal(normalized, (*nestedObjectBaseAlias)(obj))
}
