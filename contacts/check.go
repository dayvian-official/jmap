package contacts

import (
	"encoding/json/v2"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/dayvian-official/jmap"
	"github.com/dayvian-official/jmap/internal/jsobject"
)

// Check reports what RFC 9553 does not allow in a card, as an [*jmap.Error] of
// the type "invalidProperties", or nil. [Register] does this for everything that
// clients send. Use it for a card from elsewhere.
func (c *Card) Check() error { return refuse(problems(c)) }

func refuse(found []jsobject.Problem) error {
	if len(found) == 0 {
		return nil
	}
	var names []string
	for _, p := range found {
		names = append(names, p.Property)
	}
	slices.Sort(names)
	return jmap.Invalid(found[0].String(), slices.Compact(names)...)
}

// Localizing a card needs a copy of it for each language, so there is a limit to
// the bytes of all copies together.
const maxLocalized = 5_000_000

func problems(c *Card) []jsobject.Problem {
	found := jsobject.Check(c, more)
	if len(c.Localizations) == 0 {
		return found
	}
	bad := func(language, text string) {
		found = append(found, jsobject.Problem{Property: "localizations", Path: "localizations/" + language, Text: text})
	}
	raw, err := json.Marshal(c)
	if err != nil || len(raw)*len(c.Localizations) > maxLocalized {
		bad("", "is too large")
		return found
	}
	for language := range c.Localizations {
		other, err := c.Localize(language)
		if err != nil {
			bad(language, "does not fit the card")
			continue
		}
		for _, p := range jsobject.Check(other, more) {
			// What is wrong in the card itself was already reported.
			if !slices.Contains(found, p) {
				bad(language, "gives a wrong value: "+p.String())
				break
			}
		}
	}
	return found
}

// Localize returns the card in another language, or the card itself if it has
// no localization for that language tag.
func (c *Card) Localize(language string) (*Card, error) {
	patch, ok := c.Localizations[language]
	if !ok {
		return c, nil
	}
	for path := range patch {
		if name, _, _ := strings.Cut(path, "/"); name == "localizations" {
			return nil, jsobject.ErrPatch
		}
	}
	plain := *c
	plain.Localizations = nil
	raw, err := json.Marshal(plain)
	if err != nil {
		return nil, err
	}
	var o map[string]any
	if err := json.Unmarshal(raw, &o); err != nil {
		return nil, err
	}
	if err := jsobject.Patch(o, patch); err != nil {
		return nil, err
	}
	if _, ok := patch["language"]; !ok {
		o["language"] = language
	}
	if raw, err = json.Marshal(o); err != nil {
		return nil, err
	}
	out := &Card{}
	return out, json.Unmarshal(raw, out)
}

// more checks the rules about several properties together.
func more(v any) (property, text string) {
	switch v := v.(type) {
	case *Card:
		switch {
		case v.Type != "Card":
			return "@type", "must be Card"
		case v.Version != "1.0":
			return "version", "must be 1.0"
		case v.Members != nil && v.Kind != "group":
			return "members", "is only for a card of the kind group"
		}
	case *Name:
		kinds, values, phonetic := make([]string, 0), make([]string, 0), false
		for _, p := range v.Components {
			kinds, values, phonetic = append(kinds, p.Kind), append(values, p.Value), phonetic || p.Phonetic != ""
		}
		if v.Components == nil && v.Full == "" {
			return "full", "is required without components"
		}
		for kind := range v.SortAs {
			if !slices.Contains(kinds, kind) {
				return "sortAs", "has a kind that is not in components"
			}
		}
		return parts(v.Components != nil, kinds, v.IsOrdered, v.DefaultSeparator, phonetic, v.PhoneticScript, v.PhoneticSystem)
	case *Address:
		if v.Components == nil && v.Full == "" && v.CountryCode == "" && v.Coordinates == "" && v.TimeZone == "" {
			return "full", "or another part of the address is required"
		}
		if v.CountryCode != "" && (len(v.CountryCode) != 2 || !jsobject.IsLanguage(v.CountryCode)) {
			return "countryCode", "must have two letters"
		}
		if v.Coordinates != "" && !strings.HasPrefix(v.Coordinates, "geo:") {
			return "coordinates", "must start with geo:"
		}
		kinds, phonetic := make([]string, 0), false
		for _, p := range v.Components {
			kinds, phonetic = append(kinds, p.Kind), phonetic || p.Phonetic != ""
		}
		return parts(v.Components != nil, kinds, v.IsOrdered, v.DefaultSeparator, phonetic, v.PhoneticScript, v.PhoneticSystem)
	case *Organization:
		if v.Name == "" && len(v.Units) == 0 {
			return "name", "or units is required"
		}
	case *SpeakToAs:
		if v.GrammaticalGender == "" && len(v.Pronouns) == 0 {
			return "pronouns", "or grammaticalGender is required"
		}
	case *EmailAddress:
		// People keep addresses that do not work, so this only finds what
		// cannot be an address at all.
		if v.Address != "" && (!strings.Contains(v.Address, "@") || hasControl(v.Address)) {
			return "address", "is not an email address"
		}
	case *OnlineService:
		if v.URI == "" && v.User == "" {
			return "uri", "or user is required"
		}
	case *Media:
		if (v.URI == "") == (v.BlobID == "") {
			return "uri", "or blobId is required, and not both"
		}
	case *Author:
		if v.Name == "" && v.URI == "" {
			return "name", "or uri is required"
		}
	case *PartialDate:
		return date(v)
	}
	return "", ""
}

// parts checks what names and addresses have in common.
func parts(has bool, kinds []string, ordered bool, separator *string, phonetic bool, script, system string) (property, text string) {
	if separator != nil && (!has || !ordered) {
		return "defaultSeparator", "is only for components with isOrdered"
	}
	if phonetic && script == "" && system == "" {
		return "phoneticSystem", "or phoneticScript is required for phonetic"
	}
	if script != "" && (len(script) != 4 || !jsobject.IsLanguage(script)) {
		return "phoneticScript", "must have four letters"
	}
	real := false
	for i, kind := range kinds {
		if kind != "separator" {
			real = true
			continue
		}
		if !ordered {
			return "components", "can only have a separator with isOrdered"
		}
		if i > 0 && kinds[i-1] == "separator" {
			return "components", "cannot have two separators after each other"
		}
	}
	if has && !real {
		return "components", "is empty"
	}
	return "", ""
}

func date(d *PartialDate) (property, text string) {
	if d.Type == "Timestamp" {
		if d.UTC == nil || d.Year != 0 || d.Month != 0 || d.Day != 0 || d.CalendarScale != "" {
			return "utc", "is required for a Timestamp, and nothing else"
		}
		return "", ""
	}
	switch {
	case d.UTC != nil:
		return "utc", `is only for the "@type" Timestamp`
	case d.Year == 0 && d.Month == 0:
		return "year", "or month is required"
	case d.Day != 0 && d.Month == 0:
		return "month", "is required for day"
	case d.Month != 0 && d.Day == 0 && d.Year == 0:
		return "day", "or year is required for month"
	}
	if d.Day != 0 && d.Month <= 12 {
		year := int(d.Year)
		if year == 0 {
			year = 2000 // a leap year, because it can be 29 February
		}
		if last := time.Date(year, time.Month(d.Month)+1, 0, 0, 0, 0, 0, time.UTC).Day(); int(d.Day) > last {
			return "day", fmt.Sprintf("is after the last day of the month, %d", last)
		}
	}
	return "", ""
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f })
}
