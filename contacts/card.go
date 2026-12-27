package contacts

import (
	"encoding/json/jsontext"

	"github.com/dayvian-official/jmap"
)

// Other has the properties that this package does not know. They come from a
// vendor, such as "example.com:color", or from a newer version of the standard.
// Storage must keep them.
type Other map[string]jsontext.Value

// Card is a contact: a JSContact Card (RFC 9553) with the additions of RFC 9610.
// Storage must keep to these rules:
//
//   - Two cards in an account cannot have the same UID. Return [ErrDuplicate].
//   - Every address book in AddressBookIDs exists, and the user may write in it.
//     That is also needed for one that a card leaves.
//   - Keep everything, including [Other] at every level.
//   - A photo in a "data:" URI, for example from a vCard, is better returned as
//     a BlobID with a MediaType, so that clients load it only when needed.
//
// An empty text or 0 is the same as a property that is not there.
type Card struct {
	ID             jmap.ID           `json:"id"`
	AddressBookIDs jmap.Set[jmap.ID] `json:"addressBookIds"`

	Type     string              `json:"@type"`   // always "Card"
	Version  string              `json:"version"` // always "1.0"
	UID      string              `json:"uid" js:"required"`
	Kind     string              `json:"kind,omitzero" js:"enum=individual|group|org|location|device|application"` // empty means "individual"
	Created  *jmap.UTCDate       `json:"created,omitzero"`
	Updated  *jmap.UTCDate       `json:"updated,omitzero"`
	Language string              `json:"language,omitzero" js:"language"`
	ProdID   string              `json:"prodId,omitzero"`
	Members  jmap.Set[string]    `json:"members,omitzero"` // the UIDs of the cards in a group
	Related  map[string]Relation `json:"relatedTo,omitzero"`

	Name          *Name                    `json:"name,omitzero"`
	Nicknames     map[jmap.ID]Nickname     `json:"nicknames,omitzero"`
	Organizations map[jmap.ID]Organization `json:"organizations,omitzero"`
	SpeakToAs     *SpeakToAs               `json:"speakToAs,omitzero"`
	Titles        map[jmap.ID]Title        `json:"titles,omitzero"`

	Emails              map[jmap.ID]EmailAddress      `json:"emails,omitzero"`
	OnlineServices      map[jmap.ID]OnlineService     `json:"onlineServices,omitzero"`
	Phones              map[jmap.ID]Phone             `json:"phones,omitzero"`
	PreferredLanguages  map[jmap.ID]LanguagePref      `json:"preferredLanguages,omitzero"`
	Calendars           map[jmap.ID]Calendar          `json:"calendars,omitzero"`
	SchedulingAddresses map[jmap.ID]SchedulingAddress `json:"schedulingAddresses,omitzero"`
	Addresses           map[jmap.ID]Address           `json:"addresses,omitzero"`

	CryptoKeys  map[jmap.ID]CryptoKey `json:"cryptoKeys,omitzero"`
	Directories map[jmap.ID]Directory `json:"directories,omitzero"`
	Links       map[jmap.ID]Link      `json:"links,omitzero"`
	Media       map[jmap.ID]Media     `json:"media,omitzero"`

	// Localizations are changes to the card for other languages, by language
	// tag. Each has paths such as "titles/t1/name" with their value.
	Localizations map[string]map[string]jsontext.Value `json:"localizations,omitzero" js:"language"`

	Anniversaries map[jmap.ID]Anniversary  `json:"anniversaries,omitzero"`
	Keywords      jmap.Set[string]         `json:"keywords,omitzero"`
	Notes         map[jmap.ID]Note         `json:"notes,omitzero"`
	PersonalInfo  map[jmap.ID]PersonalInfo `json:"personalInfo,omitzero"`

	Other Other `json:",embed"`
}

// SetDefaults implements [jmap.Defaulter].
func (c *Card) SetDefaults() { c.Type, c.Version = "Card", "1.0" }

// IsGroup reports whether the card is a group of contacts.
func (c *Card) IsGroup() bool { return c.Kind == "group" }

// The parts of a [Card]. Type is the "@type" of the standard, which is only
// needed for a [PartialDate] that is a moment. Contexts are "private", "work" or
// a value of a vendor. Pref is 1 to 100, and 1 is what someone prefers most.
type (
	// Relation says how another card relates to this one.
	Relation struct {
		Type     string           `json:"@type,omitzero"`
		Relation jmap.Set[string] `json:"relation,omitzero" js:"enum=acquaintance|agent|child|co-resident|co-worker|colleague|contact|crush|date|emergency|friend|kin|me|met|muse|neighbor|parent|sibling|spouse|sweetheart"`
		Other    Other            `json:",embed"`
	}

	// Name has Components, Full or both.
	Name struct {
		Type             string            `json:"@type,omitzero"`
		Components       []NameComponent   `json:"components,omitzero"`
		IsOrdered        bool              `json:"isOrdered,omitzero"`
		DefaultSeparator *string           `json:"defaultSeparator,omitzero"`
		Full             string            `json:"full,omitzero"`
		SortAs           map[string]string `json:"sortAs,omitzero" js:"enum=title|given|given2|surname|surname2|credential|generation"`
		PhoneticScript   string            `json:"phoneticScript,omitzero"`
		PhoneticSystem   string            `json:"phoneticSystem,omitzero" js:"enum=ipa|jyut|piny"`
		Other            Other             `json:",embed"`
	}

	// NameComponent is a part of a name.
	NameComponent struct {
		Type     string `json:"@type,omitzero"`
		Kind     string `json:"kind" js:"required,enum=title|given|given2|surname|surname2|credential|generation|separator"`
		Value    string `json:"value"`
		Phonetic string `json:"phonetic,omitzero"`
		Other    Other  `json:",embed"`
	}

	// Nickname is another name for someone.
	Nickname struct {
		Type     string           `json:"@type,omitzero"`
		Name     string           `json:"name" js:"required"`
		Contexts jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref     int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Other    Other            `json:",embed"`
	}

	// Organization has a Name, Units or both.
	Organization struct {
		Type     string           `json:"@type,omitzero"`
		Name     string           `json:"name,omitzero"`
		Units    []OrgUnit        `json:"units,omitzero"` // the largest first
		SortAs   string           `json:"sortAs,omitzero"`
		Contexts jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Other    Other            `json:",embed"`
	}

	// OrgUnit is a part of an organization, such as a department.
	OrgUnit struct {
		Type   string `json:"@type,omitzero"`
		Name   string `json:"name" js:"required"`
		SortAs string `json:"sortAs,omitzero"`
		Other  Other  `json:",embed"`
	}

	// SpeakToAs says how to address someone.
	SpeakToAs struct {
		Type              string               `json:"@type,omitzero"`
		GrammaticalGender string               `json:"grammaticalGender,omitzero" js:"enum=animate|common|feminine|inanimate|masculine|neuter"`
		Pronouns          map[jmap.ID]Pronouns `json:"pronouns,omitzero"`
		Other             Other                `json:",embed"`
	}

	// Pronouns are for example "she/her" or "they/them".
	Pronouns struct {
		Type     string           `json:"@type,omitzero"`
		Pronouns string           `json:"pronouns" js:"required"`
		Contexts jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref     int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Other    Other            `json:",embed"`
	}

	// Title is a job title, or a role if Kind says so.
	Title struct {
		Type           string  `json:"@type,omitzero"`
		Name           string  `json:"name" js:"required"`
		Kind           string  `json:"kind,omitzero" js:"enum=title|role"` // empty means "title"
		OrganizationID jmap.ID `json:"organizationId,omitzero"`
		Other          Other   `json:",embed"`
	}

	// EmailAddress is an address for mail.
	EmailAddress struct {
		Type     string           `json:"@type,omitzero"`
		Address  string           `json:"address" js:"required"`
		Contexts jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref     int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Label    string           `json:"label,omitzero"`
		Other    Other            `json:",embed"`
	}

	// OnlineService is a profile or an account to chat with. It has a URI, a
	// User or both.
	OnlineService struct {
		Type     string           `json:"@type,omitzero"`
		Service  string           `json:"service,omitzero"`
		URI      string           `json:"uri,omitzero" js:"uri"`
		User     string           `json:"user,omitzero"`
		Contexts jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref     int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Label    string           `json:"label,omitzero"`
		Other    Other            `json:",embed"`
	}

	// Phone has a number as text or as a URI, such as "tel:+1-555-555-5555".
	Phone struct {
		Type     string           `json:"@type,omitzero"`
		Number   string           `json:"number" js:"required"`
		Features jmap.Set[string] `json:"features,omitzero" js:"enum=mobile|voice|text|video|main-number|textphone|fax|pager"`
		Contexts jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref     int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Label    string           `json:"label,omitzero"`
		Other    Other            `json:",embed"`
	}

	// LanguagePref is a language that someone likes to be contacted in.
	LanguagePref struct {
		Type     string           `json:"@type,omitzero"`
		Language string           `json:"language" js:"required,language"`
		Contexts jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref     int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Other    Other            `json:",embed"`
	}

	// Calendar is the address of a calendar.
	Calendar struct {
		Type      string           `json:"@type,omitzero"`
		Kind      string           `json:"kind" js:"required,enum=calendar|freeBusy"`
		URI       string           `json:"uri" js:"required,uri"`
		MediaType string           `json:"mediaType,omitzero"`
		Contexts  jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref      int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Label     string           `json:"label,omitzero"`
		Other     Other            `json:",embed"`
	}

	// SchedulingAddress is where invitations go, such as
	// "mailto:jane@example.com".
	SchedulingAddress struct {
		Type     string           `json:"@type,omitzero"`
		URI      string           `json:"uri" js:"required,uri"`
		Contexts jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref     int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Label    string           `json:"label,omitzero"`
		Other    Other            `json:",embed"`
	}

	// Address is a postal address or a place. It has at least one of
	// Components, Full, CountryCode, Coordinates and TimeZone.
	Address struct {
		Type             string             `json:"@type,omitzero"`
		Components       []AddressComponent `json:"components,omitzero"`
		IsOrdered        bool               `json:"isOrdered,omitzero"`
		DefaultSeparator *string            `json:"defaultSeparator,omitzero"`
		Full             string             `json:"full,omitzero"`
		CountryCode      string             `json:"countryCode,omitzero"`          // such as "NL"
		Coordinates      string             `json:"coordinates,omitzero" js:"uri"` // such as "geo:52.37,4.89"
		TimeZone         string             `json:"timeZone,omitzero"`             // such as "Europe/Amsterdam"
		Contexts         jmap.Set[string]   `json:"contexts,omitzero" js:"enum=private|work|billing|delivery"`
		Pref             int64              `json:"pref,omitzero" js:"min=1,max=100"`
		PhoneticScript   string             `json:"phoneticScript,omitzero"`
		PhoneticSystem   string             `json:"phoneticSystem,omitzero" js:"enum=ipa|jyut|piny"`
		Other            Other              `json:",embed"`
	}

	// AddressComponent is a part of an address.
	AddressComponent struct {
		Type     string `json:"@type,omitzero"`
		Kind     string `json:"kind" js:"required,enum=room|apartment|floor|building|number|name|block|subdistrict|district|locality|region|postcode|country|direction|landmark|postOfficeBox|separator"`
		Value    string `json:"value"`
		Phonetic string `json:"phonetic,omitzero"`
		Other    Other  `json:",embed"`
	}

	// CryptoKey is a public key or a certificate.
	CryptoKey struct {
		Type      string           `json:"@type,omitzero"`
		Kind      string           `json:"kind,omitzero"`
		URI       string           `json:"uri" js:"required,uri"`
		MediaType string           `json:"mediaType,omitzero"`
		Contexts  jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref      int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Label     string           `json:"label,omitzero"`
		Other     Other            `json:",embed"`
	}

	// Directory is a directory with someone in it, or their entry there.
	Directory struct {
		Type      string           `json:"@type,omitzero"`
		Kind      string           `json:"kind" js:"required,enum=directory|entry"`
		URI       string           `json:"uri" js:"required,uri"`
		MediaType string           `json:"mediaType,omitzero"`
		ListAs    int64            `json:"listAs,omitzero" js:"min=1"`
		Contexts  jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref      int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Label     string           `json:"label,omitzero"`
		Other     Other            `json:",embed"`
	}

	// Link is any other address on the web.
	Link struct {
		Type      string           `json:"@type,omitzero"`
		Kind      string           `json:"kind,omitzero" js:"enum=contact"`
		URI       string           `json:"uri" js:"required,uri"`
		MediaType string           `json:"mediaType,omitzero"`
		Contexts  jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref      int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Label     string           `json:"label,omitzero"`
		Other     Other            `json:",embed"`
	}

	// Media is a photo, logo or sound, with either a URI or a BlobID. A file
	// for a photo or logo is always an image, and MediaType is what the file
	// really is.
	Media struct {
		Type      string           `json:"@type,omitzero"`
		Kind      string           `json:"kind" js:"required,enum=photo|sound|logo"`
		URI       string           `json:"uri,omitzero" js:"uri"`
		BlobID    jmap.ID          `json:"blobId,omitzero"`
		MediaType string           `json:"mediaType,omitzero"`
		Contexts  jmap.Set[string] `json:"contexts,omitzero" js:"enum=private|work"`
		Pref      int64            `json:"pref,omitzero" js:"min=1,max=100"`
		Label     string           `json:"label,omitzero"`
		Other     Other            `json:",embed"`
	}

	// Anniversary is a date to remember.
	Anniversary struct {
		Type  string      `json:"@type,omitzero"`
		Kind  string      `json:"kind" js:"required,enum=birth|death|wedding"`
		Date  PartialDate `json:"date" js:"required"`
		Place *Address    `json:"place,omitzero"`
		Other Other       `json:",embed"`
	}

	// PartialDate is a date of which the year or the day may be missing. With
	// the Type "Timestamp" it is a moment instead, and only UTC is set.
	PartialDate struct {
		Type          string        `json:"@type,omitzero" js:"type=PartialDate|Timestamp"`
		Year          int64         `json:"year,omitzero" js:"min=1,max=9999"`
		Month         int64         `json:"month,omitzero" js:"min=1,max=12"`
		Day           int64         `json:"day,omitzero" js:"min=1,max=31"`
		CalendarScale string        `json:"calendarScale,omitzero"`
		UTC           *jmap.UTCDate `json:"utc,omitzero"`
		Other         Other         `json:",embed"`
	}

	// Note is free text.
	Note struct {
		Type    string        `json:"@type,omitzero"`
		Note    string        `json:"note" js:"required"`
		Created *jmap.UTCDate `json:"created,omitzero"`
		Author  *Author       `json:"author,omitzero"`
		Other   Other         `json:",embed"`
	}

	// Author is who wrote a note.
	Author struct {
		Type  string `json:"@type,omitzero"`
		Name  string `json:"name,omitzero"`
		URI   string `json:"uri,omitzero" js:"uri"`
		Other Other  `json:",embed"`
	}

	// PersonalInfo is what someone likes or is good at.
	PersonalInfo struct {
		Type   string `json:"@type,omitzero"`
		Kind   string `json:"kind" js:"required,enum=expertise|hobby|interest"`
		Value  string `json:"value" js:"required"`
		Level  string `json:"level,omitzero" js:"enum=high|medium|low"`
		ListAs int64  `json:"listAs,omitzero" js:"min=1"`
		Label  string `json:"label,omitzero"`
		Other  Other  `json:",embed"`
	}
)
