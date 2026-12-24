package pnr

import (
	"errors"
	"strings"
	"testing"
)

// The texts are the ones of Delta's agency policy "Compliance With IATA
// Standard of SSRCTCE/M/R Fields for Customer Contact Data" (pro.delta.com,
// read 24 December 2026): the part of each entry after the status and the
// slash. The addresses are written out by hand from the rule on that page.
func TestTheContactTextsOfThePublishedEntries(t *testing.T) {
	for _, c := range []struct{ text, address, language string }{
		{"J.SMITH//YAHOO.COM", "j.smith@yahoo.com", ""},              // Worldspan, Apollo
		{"A.LOPEZ//YAHOO.COM", "a.lopez@yahoo.com", ""},              // Galileo, TravelSky
		{"A.LOPEZ//YAHOO.COM/DE", "a.lopez@yahoo.com", "DE"},         // Galileo, with a language
		{"LOPEZ.ANGEL//GMAIL.COM/SP", "lopez.angel@gmail.com", "SP"}, // Amadeus, with a code that is not ISO 639-1
		{"JOHN.SMITH//AOL.COM/EN", "john.smith@aol.com", "EN"},       // Sabre
		{"J-A.SMITH//YAHOO.COM", "j-a.smith@yahoo.com", ""},          // Worldspan: a dash as it is
		{"/J.SMITH//YAHOO.COM", "j.smith@yahoo.com", ""},             // with the slash of the entry
	} {
		address, language := DecodeContactEmail(c.text)
		if address != c.address || language != c.language {
			t.Errorf("%q reads as %q in %q, want %q in %q", c.text, address, language, c.address, c.language)
		}
	}
	for _, c := range []struct{ text, number, language string }{
		{"12021234567", "12021234567", ""},         // Galileo, Apollo, Worldspan
		{"49 6987654321/DE", "496987654321", "DE"}, // Galileo, with a space in the number
		{"496987654321/DE", "496987654321", "DE"},  // Worldspan
		{"1234567890/IN", "1234567890", "IN"},      // Amadeus
		{"136111183249", "136111183249", ""},       // TravelSky
		{"REFUSED", "", ""},                        // no number
		{"12021234567/P1/S2", "", ""},              // an entry's own references are not a number
		{"1202123456789012345", "", ""},            // more digits than a phone number has
	} {
		number, language := DecodeContactMobile(c.text)
		if number != c.number || language != c.language {
			t.Errorf("%q reads as %q in %q, want %q in %q", c.text, number, language, c.number, c.language)
		}
	}
}

// The 3 substitutes, each worked by hand: "//" for "@", ".." for "_" and
// "./" for "-". The text is in upper case, and reads back in lower case.
func TestAnAddressIsWrittenWithTheSubstitutes(t *testing.T) {
	for _, c := range []struct{ address, text string }{
		{"john.smith@example.com", "JOHN.SMITH//EXAMPLE.COM"},
		{"John_Smith@example.com", "JOHN..SMITH//EXAMPLE.COM"},
		{"john-smith@example.com", "JOHN./SMITH//EXAMPLE.COM"},
		{"j_s-t@my-mail.example.org", "J..S./T//MY./MAIL.EXAMPLE.ORG"},
		{"a+b@example.net", "A+B//EXAMPLE.NET"},
		{"x-@example.com", "X.///EXAMPLE.COM"}, // the mailbox ends with a dash
		{"a@host-de", "A//HOST./DE"},           // a dash and 2 letters are not a language
	} {
		text, err := EncodeContactEmail(c.address)
		if err != nil || text != c.text {
			t.Errorf("%q is written %q (%v), want %q", c.address, text, err, c.text)
			continue
		}
		if back, lang := DecodeContactEmail(text); back != strings.ToLower(c.address) || lang != "" {
			t.Errorf("%q reads back as %q in %q, want %q", text, back, lang, strings.ToLower(c.address))
		}
	}
	// What the text cannot carry is refused, and not written wrong.
	for _, bad := range []string{
		"john.smith.example.com", // no @
		"john@smith@example.com", // 2
		"@example.com",           // no mailbox
		"john@",                  // no domain
		"john/smith@example.com", // a slash reads as the language
		"john smith@example.com", // a space
		"john!smith@example.com", // no substitute
		"a._b@example.com",       // "A...B" reads back as a_.b
		"jöhn@example.com",       // not a teletype letter
	} {
		if text, err := EncodeContactEmail(bad); err == nil || !errors.Is(err, ErrContact) {
			t.Errorf("%q is written %q, want it refused", bad, text)
		}
	}
	// "a_.b" is the reading of "A...B", so it is carried.
	if text, err := EncodeContactEmail("a_.b@example.com"); err != nil || text != "A...B//EXAMPLE.COM" {
		t.Errorf("a_.b@example.com is written %q (%v), want A...B//EXAMPLE.COM", text, err)
	}
}

func TestAPhoneNumberIsWrittenAsItsDigits(t *testing.T) {
	for _, c := range []struct{ number, text string }{
		{"+44 7700 900123", "447700900123"},
		{"1 (202) 555-0143", "12025550143"},
		{"447700900123", "447700900123"},
	} {
		if text, err := EncodeContactMobile(c.number); err != nil || text != c.text {
			t.Errorf("%q is written %q (%v), want %q", c.number, text, err, c.text)
		}
	}
	// 6 digits, a letter, 16 digits and nothing.
	for _, bad := range []string{"555-014", "+44 7700 900123 ext 4", "1234567890123456", ""} {
		if text, err := EncodeContactMobile(bad); err == nil {
			t.Errorf("%q is written %q, want it refused", bad, text)
		}
	}
}

// A record of 4 passengers. The first has an address and a number of her
// own. The second refused. The third has a request whose text is no
// contact. The fourth has nothing of his own. The booking has a number
// that names nobody.
//
//   - 1 is reached at her own address and number.
//   - 2 refused: the booking's number is not hers.
//   - 3 and 4 are reached at the booking's number.
//
// With no contact of the booking, 3 and 4 have none, and are not refused.
func TestThePassengersContactIsTheirOwnAndThenTheBookings(t *testing.T) {
	ssr := func(code string, pax int, text string) SSR {
		return SSR{Code: code, Carrier: "YY", Status: "HK", Count: 1, PaxRef: pax, Text: text}
	}
	rec := &PNR{RecordLocator: "CTC001",
		Passengers: []Passenger{{Ref: 1, Surname: "LOPEZ", Given: "ANA"}, {Ref: 2, Surname: "LOPEZ", Given: "BEN"}, {Ref: 3, Surname: "LOPEZ", Given: "CAL"}, {Ref: 4, Surname: "LOPEZ", Given: "DAN"}},
		SSRs: []SSR{
			ssr("VGML", 1, ""),
			ssr(SSRContactEmail, 1, "ANA.LOPEZ//EXAMPLE.COM/ES"),
			ssr(SSRContactMobile, 1, "447700900111/EN"),
			ssr(SSRContactRefused, 2, "REFUSED"),
			ssr(SSRContactEmail, 3, "NOT AN ADDRESS"),
			ssr(SSRContactMobile, 0, "12025550143"),
		}}
	want := []PassengerContact{
		{PaxRef: 1, Email: "ana.lopez@example.com", Mobile: "447700900111", Language: "ES"},
		{PaxRef: 2, Refused: true},
		{PaxRef: 3, Mobile: "12025550143", Shared: true},
		{PaxRef: 4, Mobile: "12025550143", Shared: true},
	}
	for i, w := range want {
		if got := rec.ContactFor(i + 1); got != w {
			t.Errorf("passenger %d: %+v, want %+v", i+1, got, w)
		}
	}
	if !want[0].Reachable() || want[1].Reachable() {
		t.Error("a passenger with an address is reachable, and one who refused is not")
	}
	rec.SSRs = rec.SSRs[:5]
	for _, ref := range []int{3, 4} {
		if got := rec.ContactFor(ref); got != (PassengerContact{PaxRef: ref}) {
			t.Errorf("passenger %d with no contact of the booking: %+v, want none and no refusal", ref, got)
		}
	}
	// The first request that reads as a contact is the contact. Passenger 3
	// has an address after the text that is none, and then another.
	// Passenger 1 has a second address and a second number.
	rec.SSRs = append(rec.SSRs,
		ssr(SSRContactEmail, 3, "CAL//EXAMPLE.COM"), ssr(SSRContactEmail, 3, "LATER//EXAMPLE.COM"),
		ssr(SSRContactEmail, 1, "OTHER//EXAMPLE.COM"), ssr(SSRContactMobile, 1, "12025550199"))
	if got := rec.ContactFor(3); got.Email != "cal@example.com" {
		t.Errorf("passenger 3 with an address after a text that is none: %+v", got)
	}
	if got := rec.ContactFor(1); got != want[0] {
		t.Errorf("passenger 1 with a second address and number: %+v, want the first of each", got)
	}
	rec.SSRs = rec.SSRs[:5]
	// The booking's refusal is each passenger's who has nothing of their own.
	rec.SSRs = append(rec.SSRs, ssr(SSRContactRefused, 0, "REFUSED"))
	if got := rec.ContactFor(4); got != (PassengerContact{PaxRef: 4, Refused: true, Shared: true}) {
		t.Errorf("passenger 4 of a booking that refused: %+v", got)
	}
	if got := rec.ContactFor(1); got.Refused || got.Email == "" {
		t.Errorf("passenger 1 has her own contact in a booking that refused: %+v", got)
	}
}

func TestAContactRequestIsMadeFromAContact(t *testing.T) {
	s, err := ContactSSR(SSRContactEmail, "ba", 2, "Jane_Doe@example.org", "en")
	if err != nil || s != (SSR{Code: "CTCE", Carrier: "BA", Status: "HK", Count: 1, PaxRef: 2, Text: "JANE..DOE//EXAMPLE.ORG/EN", Sensitive: true}) {
		t.Errorf("the request for an address: %+v (%v)", s, err)
	}
	s, err = ContactSSR(SSRContactMobile, AnyCarrier, 0, "+1 202 555 0143", "")
	if err != nil || s != (SSR{Code: "CTCM", Carrier: "YY", Status: "HK", Count: 1, Text: "12025550143", Sensitive: true}) {
		t.Errorf("the request for a number: %+v (%v)", s, err)
	}
	s, err = ContactSSR(SSRContactRefused, AnyCarrier, 1, "", "")
	if err != nil || s != (SSR{Code: "CTCR", Carrier: "YY", Status: "HK", Count: 1, PaxRef: 1, Text: "REFUSED"}) {
		t.Errorf("the request for a refusal: %+v (%v)", s, err)
	}
	for _, bad := range []struct{ code, value, language string }{
		{SSRContactEmail, "no address", ""},
		{SSRContactEmail, "a@example.com", "ENG"},
		{SSRContactMobile, "12", ""},
		{"VGML", "a@example.com", ""},
	} {
		if s, err := ContactSSR(bad.code, "BA", 1, bad.value, bad.language); err == nil {
			t.Errorf("%s %q %q made %+v, want it refused", bad.code, bad.value, bad.language, s)
		}
	}
	if !IsContactSSR("ctce") || !IsContactSSR("CTCR") || IsContactSSR("CTCT") {
		t.Error("the contact requests are CTCE, CTCM and CTCR")
	}
	if !ContactSensitive("CTCM") || ContactSensitive("CTCR") {
		t.Error("an address and a number are personal data, and a refusal is not")
	}
	// A copy for a party that may not see travel documents has no contact.
	s, _ = ContactSSR(SSRContactEmail, "BA", 1, "jane@example.org", "")
	rec := &PNR{Passengers: []Passenger{{Ref: 1, Surname: "DOE", Given: "JANE"}}, SSRs: []SSR{s}}
	if got := rec.ContactFor(1); got.Email != "jane@example.org" {
		t.Fatalf("the record's contact is %+v", got)
	}
	if got := rec.Redacted().ContactFor(1); got.Reachable() {
		t.Errorf("a redacted copy still has the contact %+v", got)
	}
}

// What reads as an address has 1 "@" and nothing that an address cannot
// have, whatever the text.
func FuzzDecodeContactEmail(f *testing.F) {
	for _, s := range []string{"J.SMITH//YAHOO.COM", "A.LOPEZ//YAHOO.COM/DE", "X.///EXAMPLE.COM", "A...B//C./D.E/FR", "//", "A//", "///", "A//B/C/DE"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, text string) {
		address, language := DecodeContactEmail(text)
		if address == "" {
			if language != "" {
				t.Fatalf("%q has the language %q and no address", text, language)
			}
			return
		}
		if strings.Count(address, "@") != 1 || strings.ContainsAny(address, "/ ") || strings.HasPrefix(address, "@") || strings.HasSuffix(address, "@") {
			t.Fatalf("%q reads as %q, which is no address", text, address)
		}
		if language != "" && !isLanguage(language) {
			t.Fatalf("%q has the language %q", text, language)
		}
	})
}
