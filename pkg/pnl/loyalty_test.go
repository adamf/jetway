package pnl

import "testing"

// The element of a name list that carries a member's number. The forms
// are those of the data element directory for passenger messages, as a
// public reproduction of it gives them: .R/FQTV AI 43211, with the
// passenger after a hyphen when the item has more than 1,
// .R/FQTV JD 98765432-1BAKER/JANEMRS, a request for an award,
// .R/FQTR JD 12345678, and the frequent traveller element,
// .F/KL 123456789.
func TestTheFrequentFlyerElementOfANameList(t *testing.T) {
	if got := FrequentFlyerElement("fqtv", "ai", "43211", ""); got != ".R/FQTV AI 43211" {
		t.Errorf("the element is %q", got)
	}
	if got := FrequentFlyerElement("FQTV", "JD", "98765432", "BAKER/JANEMRS"); got != ".R/FQTV JD 98765432-1BAKER/JANEMRS" {
		t.Errorf("the element with a name is %q", got)
	}
	for el, want := range map[string][4]string{
		".R/FQTV AI 43211":                   {"FQTV", "AI", "43211", ""},
		".R/FQTV JD 98765432-1BAKER/JANEMRS": {"FQTV", "JD", "98765432", "BAKER/JANEMRS"},
		".R/FQTR JD 12345678":                {"FQTR", "JD", "12345678", ""},
		".R/FQTU BA 777-1LE BON/SIMONMR":     {"FQTU", "BA", "777", "LE BON/SIMONMR"},
		".R/FQTS BA 777":                     {"FQTS", "BA", "777", ""},
		".F/KL 123456789":                    {"FQTV", "KL", "123456789", ""},
	} {
		code, carrier, number, name, ok := ReadFrequentFlyer(el)
		if got := [4]string{code, carrier, number, name}; !ok || got != want {
			t.Errorf("%s is read as %v (%v), want %v", el, got, ok, want)
		}
	}
	for _, el := range []string{".R/VGML HK1", ".R/FQTV", ".R/FQTV AI", ".R/FQTV AIR 43211", ".R/FQTX AI 43211", ".L/ABC123", ".F/KL", ".R/FQTV AI 43211 77", ""} {
		if code, _, _, _, ok := ReadFrequentFlyer(el); ok {
			t.Errorf("%q is read as a member's number with the code %s", el, code)
		}
	}
}
