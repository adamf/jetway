package tfm

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The files of testdata are advisories of the FAA's advisories database,
// each as its page showed it on 24 and 25 December 2026: the header, the
// message under MESSAGE or RAW TEXT, and the effective time and the
// signature under their labels. The 2 days are 23 December 2026 and 9
// July 2026.
func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func parse(t *testing.T, name string) *Advisory {
	t.Helper()
	a, err := Parse(read(t, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return a
}

var centres = []string{"ZLA", "ZAU", "ZLC", "ZTL", "ZDC", "ZNY", "ZHU", "ZJX", "ZFW", "ZOB", "ZDV", "ZOA", "ZSE", "ZBW", "ZMA", "ZKC", "ZME", "ZID", "ZAB", "ZMP"}

func TestAGroundDelayProgramAsItWasRead(t *testing.T) {
	a := parse(t, "gdp_msp_082.txt")
	want := &Advisory{Number: 82, Facility: "MSP/ZMP", Date: "12/23/2026", Title: "CDM GROUND DELAY PROGRAM", Kind: KindGDP,
		Effective: Period{From: Time{23, 17, 27}, To: Time{24, 6, 59}}, Signature: "26/12/23 17:29",
		Program: &Program{Element: "MSP", ElementType: "APT", ADLTime: "1726", Mode: "UDP",
			EstimatedFor: Period{From: Time{23, 18, 0}, To: Time{24, 5, 59}}, Cumulative: Period{From: Time{23, 18, 0}, To: Time{24, 5, 59}},
			Rates: []int{20, 20, 20, 20, 20, 20, 20, 24, 30, 30, 60, 60}, FlightsIncluded: "ALL CONTIGUOUS US DEP",
			Scope: Scope{Name: "ALL+CZY_AP", Facilities: centres}, Canadian: []string{"CYHZ", "CYOW", "CYUL", "CYYZ"},
			DelayTable: "ZMP", MaxDelay: 257, AvgDelay: 134, Condition: Condition{"WEATHER", "SNOW-ICE"},
			Comments: "ARR 30L/R WITH PERIODIC CLOSRUES\nLOW POP-UP\nTIME BY STATUS"}}
	if !reflect.DeepEqual(a, want) {
		t.Errorf("the program of Minneapolis was read as\n%+v\n%+v\nwant\n%+v\n%+v", a, a.Program, want, want.Program)
	}
	// The program has 12 rates for the 12 hours from 1800 to 0559.
	if hours := a.Program.EstimatedFor.To.On(time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)).Sub(a.Program.EstimatedFor.From.On(time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC))); hours != 11*time.Hour+59*time.Minute {
		t.Errorf("the program runs for %v, want 11 hours and 59 minutes", hours)
	}
}

func TestAProposedProgramHasAnticipatedFiguresAndATimeForAnswers(t *testing.T) {
	a := parse(t, "gdp_proposed_msp_081.txt")
	p := a.Program
	if a.Kind != KindGDP || !a.Proposed || a.Cancelled || p == nil {
		t.Fatalf("the proposal was read as %+v", a)
	}
	if p.MaxDelay != 261 || p.AvgDelay != 131 || len(p.Rates) != 12 || p.Rates[7] != 24 || p.Cumulative.To != (Time{24, 5, 59}) {
		t.Errorf("the anticipated figures are %d, %d, %v and %v", p.MaxDelay, p.AvgDelay, p.Rates, p.Cumulative)
	}
	if p.UpdatesBy != (Time{23, 17, 25}) {
		t.Errorf("users answer by %v, want 23/1725Z", p.UpdatesBy)
	}
	// A line that begins with a space continues the line before it. A
	// line with no space is a line of the comment's writer.
	want := "20 AAR DUE TO SNOW REMOVAL OPS\nSTEP UP RATES PREDICATED ON WX FORECAST\nSTACKED BACK FOR ANTICIPATED CANCELLATIONS\nCONFERENCE AT OR BEFORE 1725Z"
	if p.Comments != want {
		t.Errorf("the comment is %q, want %q", p.Comments, want)
	}
}

func TestAProgramWithAScopeByDistance(t *testing.T) {
	a := parse(t, "gdp_sfo_187.txt")
	p := a.Program
	if p.Scope.DistanceNM != 2200 || p.Scope.Name != "" || len(p.Scope.Facilities) != 0 {
		t.Errorf("the scope is %+v, want 2,200 nautical miles", p.Scope)
	}
	if !reflect.DeepEqual(p.Exempt, []string{"IAD", "DCA", "BWI", "PHL"}) {
		t.Errorf("the exempt facilities are %v", p.Exempt)
	}
	if len(p.Canadian) != 8 || p.Canadian[0] != "CYYJ" || p.Canadian[7] != "CYOW" || p.CanadianNone {
		t.Errorf("the airports of Canada are %v", p.Canadian)
	}
	// The program was extended: it takes the arrivals from 2200, and its
	// period with the earlier revisions began at 1500.
	if p.EstimatedFor.From != (Time{9, 22, 0}) || p.Cumulative.From != (Time{9, 15, 0}) || p.Cumulative.To != (Time{10, 6, 59}) {
		t.Errorf("the periods are %v and %v", p.EstimatedFor, p.Cumulative)
	}
	if !reflect.DeepEqual(p.Rates, []int{36}) || p.Condition != (Condition{"OTHER", "OTHER"}) || a.Facility != "SFO/ZOA" {
		t.Errorf("the rate is %v, the condition %v and the facility %s", p.Rates, p.Condition, a.Facility)
	}
	if p.Scope.String() != "2200" {
		t.Errorf("the scope is written %q", p.Scope.String())
	}
}

func TestAGroundStopAsItWasRead(t *testing.T) {
	a := parse(t, "gs_ase_090.txt")
	s := a.Stop
	if a.Kind != KindGS || a.Cancelled || s == nil || a.Program != nil {
		t.Fatalf("the stop was read as %+v", a)
	}
	want := &Stop{Element: "ASE", ElementType: "APT", ADLTime: "1910", Period: Period{From: Time{23, 18, 55}, To: Time{23, 20, 15}},
		Scope:    Scope{Name: "2ndTier", Facilities: []string{"ZLA", "ZAU", "ZLC", "ZHU", "ZFW", "ZOB", "ZDV", "ZOA", "ZSE", "ZKC", "ZME", "ZID", "ZAB", "ZMP"}},
		Previous: Delays{0, 0, 0}, New: Delays{453, 71, 50}, Extension: "MEDIUM", Condition: Condition{"WEATHER", "WIND"}}
	if !reflect.DeepEqual(s, want) {
		t.Errorf("the stop of Aspen was read as\n%+v\nwant\n%+v", s, want)
	}
	// A stop can take airports of Canada with the centres, and its
	// comment can be 3 lines of 1 sentence.
	l := parse(t, "gs_lga_074.txt").Stop
	if l.Scope.Name != "Manual" || !reflect.DeepEqual(l.Scope.Facilities, []string{"ZDC", "ZNY", "ZOB", "ZBW", "CYHZ", "CYOW", "CYUL", "CYYZ", "CYTZ", "CYQB"}) {
		t.Errorf("the scope of the stop of LaGuardia is %+v", l.Scope)
	}
	if l.New != (Delays{874, 88, 46}) || l.Comments != "ZNY HAS STOPPED MULTIPLE DEPARTURE ROUTES AND SURFACE IS ALREADY BECOMING CONGESTED. FURTHERMORE, THERE ARE MANY ARRIVALS INBOUND." {
		t.Errorf("the delays are %v and the comment %q", l.New, l.Comments)
	}
}

func TestTheCancellationsAsTheyWereRead(t *testing.T) {
	g := parse(t, "gdp_cnx_msp_080.txt")
	if g.Kind != KindGDP || !g.Cancelled || g.Program != nil || g.Cancel == nil {
		t.Fatalf("the cancellation of the program was read as %+v", g)
	}
	want := &Cancel{Element: "MSP", ElementType: "APT", ADLTime: "1706", Period: Period{From: Time{23, 17, 6}, To: Time{24, 3, 45}},
		Notes: []string{"FLIGHTS MAY RECEIVE NEW EDCTS DUE TO AN ACTIVE AFP"}, Comments: "EXPECT ALL CARRIER GDP TO FOLLOW."}
	if !reflect.DeepEqual(g.Cancel, want) {
		t.Errorf("the cancellation was read as %+v, want %+v", g.Cancel, want)
	}
	s := parse(t, "gs_cnx_ril_104.txt")
	if s.Kind != KindGS || !s.Cancelled || s.Cancel.Element != "RIL" || s.Cancel.Period.To != (Time{23, 21, 51}) || s.Cancel.Comments != "" || len(s.Cancel.Notes) != 1 {
		t.Errorf("the cancellation of the stop was read as %+v %+v", s, s.Cancel)
	}
	f := parse(t, "afp_cnx_fcajx7_115.txt")
	if f.Kind != KindAFP || !f.Cancelled || f.Facility != "FCAJX7" || f.Cancel.ElementType != "FCA" || f.Cancel.Period != (Period{Time{23, 22, 54}, Time{24, 13, 40}}) || f.Cancel.Comments != "OBJECTIVES MET" {
		t.Errorf("the cancellation of the airspace flow program was read as %+v %+v", f, f.Cancel)
	}
}

func TestAnAirspaceFlowProgramAsItWasRead(t *testing.T) {
	a := parse(t, "afp_fcajx7_088.txt")
	p := a.Program
	if a.Kind != KindAFP || a.Proposed || p == nil {
		t.Fatalf("the program was read as %+v", a)
	}
	if p.Element != "FCAJX7" || p.ElementType != "FCA" || p.Altitudes != "FL180 TO FL600" || p.FlightsIncluded != "ALL FLIGHTS IN FCAJX7 DYNAMIC FLIGHT LIST" {
		t.Errorf("the element is %s %s %q, for %q", p.Element, p.ElementType, p.Altitudes, p.FlightsIncluded)
	}
	if !reflect.DeepEqual(p.Rates, []int{125, 110, 90, 90, 90, 110, 110, 170, 200}) || p.MaxDelay != 437 || p.AvgDelay != 118 {
		t.Errorf("the rates are %v and the delays %d and %d", p.Rates, p.MaxDelay, p.AvgDelay)
	}
	if p.EstimatedFor != (Period{Time{23, 18, 45}, Time{24, 2, 59}}) || p.Cumulative.From != (Time{23, 15, 0}) {
		t.Errorf("the periods are %v and %v", p.EstimatedFor, p.Cumulative)
	}
	if p.Scope.Name != "MANUAL" || !reflect.DeepEqual(p.Scope.Facilities, centres) || len(p.Canadian) != 11 || p.Canadian[10] != "CYHZ" || p.DelayTable != "" {
		t.Errorf("the scope is %+v and the airports of Canada %v", p.Scope, p.Canadian)
	}
}

func TestARequiredRouteInTwoParts(t *testing.T) {
	a := parse(t, "route_rqd_016.txt")
	r := a.Route
	if a.Kind != KindRoute || r == nil || a.Number != 16 || a.Facility != "DCC" {
		t.Fatalf("the route advisory was read as %+v", a)
	}
	if r.Category != "ROUTE" || r.Action != "RQD" || !r.FlightList || r.Name != "NYSATS_TO_FL_PARTIAL" || r.ConstrainedArea != "ZNY/ZJX/ZDC" || r.Reason != "VOLUME" {
		t.Errorf("the head is %+v", r)
	}
	if !reflect.DeepEqual(r.Origins, []string{"KCDW", "KHPN", "KMMU", "KTEB"}) ||
		!reflect.DeepEqual(r.Destinations, []string{"KAPF", "KFMY", "KMCO", "KMKY", "KPIE", "KRSW", "KSRQ", "KTPA"}) {
		t.Errorf("the traffic is %v to %v", r.Origins, r.Destinations)
	}
	if !reflect.DeepEqual(r.Facilities, []string{"ZDC", "ZID", "ZJX", "ZMA", "ZNY", "ZTL"}) || r.FlightStatus != "ALL_FLIGHTS" || r.Extension != "MODERATE" || r.Remarks != "WATRS ROUTES EXEMPT." {
		t.Errorf("the facilities are %v, the status %q, the extension %q and the remarks %q", r.Facilities, r.FlightStatus, r.Extension, r.Remarks)
	}
	if r.ValidBy != "ETD" || r.Valid != (Period{Time{23, 11, 0}, Time{23, 17, 0}}) {
		t.Errorf("the route is valid by %q for %v", r.ValidBy, r.Valid)
	}
	want := []RouteLine{
		{Part: "FROM", Origins: []string{"KMMU", "KCDW", "KHPN"}, Route: ">LANNA J48 CSN FANPO Q40 ALEAN VXV"},
		{Part: "FROM", Origins: []string{"KTEB"}, Route: ">PARKE J6 HVQ SPAYD VXV"},
		{Part: "TO", Destinations: []string{"KAPF"}, Route: "VXV THRSR HONID Q81 NICKI PLYER< PIKKR7"},
		{Part: "TO", Destinations: []string{"KFMY"}, Route: "VXV THRSR HONID Q81 NICKI PLYER< TYNEE4"},
		{Part: "TO", Destinations: []string{"KMCO"}, Route: "VXV THRSR ZJAYX< GRNCH5"},
		{Part: "TO", Destinations: []string{"KMKY"}, Route: "VXV THRSR HONID Q81 NICKI PLYER< PIKKR7"},
		{Part: "TO", Destinations: []string{"KPIE"}, Route: "VXV THRSR HONID< BANGZ2"},
		{Part: "TO", Destinations: []string{"KRSW"}, Route: "VXV THRSR HONID Q81 NICKI PLYER< TYNEE4"},
		{Part: "TO", Destinations: []string{"KSRQ"}, Route: "VXV THRSR HONID< BANGZ2"},
		{Part: "TO", Destinations: []string{"KTPA"}, Route: "VXV THRSR HONID< MAATY6"},
	}
	if !reflect.DeepEqual(r.Routes, want) {
		t.Errorf("the routes are\n%+v\nwant\n%+v", r.Routes, want)
	}
	if r.TMIID != "RRDCC517" || a.Effective != (Period{Time{23, 0, 17}, Time{23, 17, 0}}) || a.Signature != "26/12/23 00:17" || a.SignedBy != "DCCOPS.lxstn32" {
		t.Errorf("the last lines are %q, %v, %q and %q", r.TMIID, a.Effective, a.Signature, a.SignedBy)
	}
}

func TestARequiredRouteWithEachRouteOnALine(t *testing.T) {
	a := parse(t, "route_rqd_211.txt")
	r := a.Route
	// The traffic is 3 lines, and the first 2 are cut inside a word: K and
	// HOU are 1 airport.
	if len(r.Origins) != 22 || r.Origins[10] != "KHOU" || r.Origins[21] != "ZME" || !reflect.DeepEqual(r.Destinations, []string{"KORD"}) {
		t.Errorf("the traffic is %d origins %v to %v", len(r.Origins), r.Origins, r.Destinations)
	}
	if r.ConstrainedArea != "ZKC / ZAU" || r.Reason != "WEATHER" || r.Modifications != "BASED ON OXI ROYKO" || r.Remarks != "" || r.Restrictions != "" {
		t.Errorf("the head is %+v", r)
	}
	if len(r.Routes) != 13 {
		t.Fatalf("the advisory has %d routes, want 13: %+v", len(r.Routes), r.Routes)
	}
	// The origins of 1 route can be 2 lines, and so can a centre with the
	// airports that it leaves out.
	third := RouteLine{Origins: []string{"KAVL", "KGSP", "KGSO", "KCHA", "KCLT", "KTYS"}, Destinations: []string{"KORD"}, Route: ">SALMS MEMFS SGF PWE OVR HANKU FOD MYRRS< FYTTE7"}
	if !reflect.DeepEqual(r.Routes[2], third) {
		t.Errorf("the third route is %+v, want %+v", r.Routes[2], third)
	}
	jax := RouteLine{Origins: []string{"ZJX(-CAE -CHS -JAX -SAV)"}, Destinations: []string{"KORD"}, Route: ">JAWJA Q116 VLKNN MEMFS SGF PWE OVR HANKU FOD MYRRS< FYTTE7"}
	if !reflect.DeepEqual(r.Routes[10], jax) {
		t.Errorf("the route of Jacksonville's centre is %+v, want %+v", r.Routes[10], jax)
	}
	if r.Routes[12].Origins[0] != "ZME" || r.Routes[12].Route != ">MEMFS SGF PWE OVR HANKU FOD MYRRS< FYTTE7" || r.TMIID != "RRDCC532" {
		t.Errorf("the last route is %+v and the initiative %q", r.Routes[12], r.TMIID)
	}
	if r.Valid != (Period{Time{9, 21, 30}, Time{10, 1, 0}}) || a.SignedBy != "DCCOPS.lxstn29" {
		t.Errorf("the route is valid for %v, signed by %q", r.Valid, a.SignedBy)
	}
}

func TestARerouteCancellationAndAnAdvisoryOfText(t *testing.T) {
	c := parse(t, "reroute_cancellation_109.txt")
	if c.Kind != KindRerouteCancel || !c.Cancelled || !reflect.DeepEqual(c.Names, []string{"CREEP_PARTIAL"}) || !reflect.DeepEqual(c.Text, []string{"REMARKS:", "ASSOCIATED RESTRICTIONS:"}) {
		t.Errorf("the reroute cancellation was read as %+v", c)
	}
	// An advisory that a traffic manager wrote as text is kept as its
	// lines.
	x := parse(t, "gs_cancellation_jfk_148.txt")
	if x.Kind != KindText || x.Title != "JFK GROUND STOP CANCELLATION" || len(x.Text) != 5 || x.Text[3] != "RELEASED FACILITIES: 2ND TIER + CZY" || x.Stop != nil || x.Cancel != nil {
		t.Errorf("the advisory of text was read as %+v", x)
	}
	if x.Effective != (Period{Time{9, 18, 44}, Time{9, 19, 45}}) {
		t.Errorf("its effective time is %v", x.Effective)
	}
}

// plain is the lines of an advisory with the labels of the page, the
// empty lines and the spaces at the ends of lines taken out, and each run
// of spaces in a line of a program made 1 space.
func plain(text string, table bool) []string {
	var out []string
	for _, l := range strings.Split(text, "\n") {
		l = strings.TrimRight(l, " ")
		if l == "" || pageLabels[l] {
			continue
		}
		if !table {
			lead := len(l) - len(strings.TrimLeft(l, " "))
			l = strings.Repeat(" ", lead) + strings.Join(strings.Fields(l), " ")
		}
		out = append(out, l)
	}
	return out
}

// Each advisory that was read is written back as it was: the same lines
// with the same words, broken at the same places. The spaces at the end
// of a line are not written, and 2 spaces between 2 words of a list are
// written as 1.
func TestEachAdvisoryIsWrittenAsItWasRead(t *testing.T) {
	files, err := filepath.Glob("testdata/*.txt")
	if err != nil || len(files) < 14 {
		t.Fatalf("%d files of testdata: %v", len(files), err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		if name == "restrictions.txt" {
			continue
		}
		table := strings.HasPrefix(name, "route_")
		text := read(t, name)
		a := parse(t, name)
		out, err := Build(a)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		got, want := plain(out, table), plain(text, table)
		if strings.Join(strings.Fields(strings.Join(got, " ")), " ") != strings.Join(strings.Fields(strings.Join(want, " ")), " ") {
			t.Errorf("%s was written with other words:\n%s", name, out)
		}
		// The writer of 1 comment began 2 lines with a space after a line
		// that is not full. Those lines are read as 1 line and written as
		// 1 line.
		if name != "gdp_proposed_msp_081.txt" && !reflect.DeepEqual(got, want) {
			for i := 0; i < len(got) || i < len(want); i++ {
				g, w := "", ""
				if i < len(got) {
					g = got[i]
				}
				if i < len(want) {
					w = want[i]
				}
				if g != w {
					t.Errorf("%s line %d:\n got %q\nwant %q", name, i+1, g, w)
				}
			}
		}
		// What is written is read as what was read.
		again, err := Parse(out)
		if err != nil || !reflect.DeepEqual(again, a) {
			t.Errorf("%s was written and read as\n%+v\nwant\n%+v (%v)", name, again, a, err)
		}
	}
}

// A route advisory is written with its empty lines too: 2 between the 2
// parts of the routes, and 1 before the name of the initiative.
func TestARouteAdvisoryIsWrittenWithItsEmptyLines(t *testing.T) {
	for _, name := range []string{"route_rqd_016.txt", "route_rqd_211.txt"} {
		text := read(t, name)
		out, err := Build(parse(t, name))
		if err != nil {
			t.Fatal(err)
		}
		trim := func(s string) string {
			lines := strings.Split(strings.TrimSpace(s), "\n")
			for i := range lines {
				lines[i] = strings.TrimRight(lines[i], " ")
			}
			return strings.Join(lines, "\n")
		}
		want := trim(strings.Replace(text, "\n\nRAW TEXT:\n\n", "\n", 1))
		if got := trim(out); got != want {
			t.Errorf("%s was written as\n%s\nwant\n%s", name, got, want)
		}
	}
}

// The origins of 1 route can be on 2 lines in the part of origins too. The
// 3 routes are of advisory 017 of 23 December 2026. Its page was read as
// text with 1 space between the columns, and the columns here are put
// back at the widths of advisory 016.
func TestOriginsOnTwoLinesInThePartOfOrigins(t *testing.T) {
	text := "ATCSCC ADVZY 017 DCC 12/23/2026 FCA RQD\n" +
		"NAME: FCA026:MIDWEST_TO_FLORIDA_PARTIAL\nCONSTRAINED AREA: ZJX/ZMA/ZTL\nREASON: VOLUME\n" +
		"VALID: FCA ENTRY TIME FROM 231100 TO 231700\nROUTES:\n\nFROM:\n" +
		pad("ORIG", 37) + "ROUTE - ORIGIN SEGMENTS\n" + pad("----", 37) + "-----------------------\n" +
		pad("KDTW KDET KYIP KPTK KFNT KLAN", 37) + ">SINKR IIU HITMN GRGIA MGMRY\n" +
		pad("KMBS", 37) + "ACORI\n" +
		pad("KMGM KBHM", 37) + ">ACORI\n" +
		pad("ZKC(-STL -SUS -PIA -BMI -BLV", 37) + ">SGF MERDN\n" +
		pad("-SPI -ALN)", 37) + "\n\n\nTO:\n" +
		pad("DEST", 37) + "ROUTE - DESTINATION SEGMENTS\n" + pad("----", 37) + "----------------------------\n" +
		pad("KAPF", 37) + "ACORI BULZI Q81 NICKI PLYER<\n" + pad("", 37) + "PIKKR7\n\nTMI ID: RRDCC516\n230019-231700\n26/12/23 00:19  DCCOPS.lxstn32"
	a, err := Parse(text)
	if err != nil {
		t.Fatal(err)
	}
	r := a.Route
	if r.Category != "FCA" || r.ValidBy != "FCA ENTRY TIME" || r.Valid != (Period{Time{23, 11, 0}, Time{23, 17, 0}}) {
		t.Errorf("the advisory is of %q, valid by %q for %v", r.Category, r.ValidBy, r.Valid)
	}
	want := []RouteLine{
		{Part: "FROM", Origins: []string{"KDTW", "KDET", "KYIP", "KPTK", "KFNT", "KLAN", "KMBS"}, Route: ">SINKR IIU HITMN GRGIA MGMRY ACORI"},
		{Part: "FROM", Origins: []string{"KMGM", "KBHM"}, Route: ">ACORI"},
		{Part: "FROM", Origins: []string{"ZKC(-STL -SUS -PIA -BMI -BLV -SPI -ALN)"}, Route: ">SGF MERDN"},
		{Part: "TO", Destinations: []string{"KAPF"}, Route: "ACORI BULZI Q81 NICKI PLYER< PIKKR7"},
	}
	if !reflect.DeepEqual(r.Routes, want) {
		t.Errorf("the routes are\n%+v\nwant\n%+v", r.Routes, want)
	}
	out, err := Build(a)
	if err != nil {
		t.Fatal(err)
	}
	// The routes are written as they were read.
	routes := func(s string) []string { return plain(s[strings.Index(s, "ROUTES:"):], true) }
	if got, want := routes(out), routes(text); !reflect.DeepEqual(got, want) {
		t.Errorf("the routes were written as\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The traffic of a route advisory is broken at 51 characters, also inside
// a word, and 2 full lines join with no space. A line that ends at a
// space is therefore written shorter than 51 characters: the 2 words at
// its end and at the start of the next line stay 2 words.
func TestTheTrafficIsNotJoinedWhereALineEndsAtASpace(t *testing.T) {
	traffic := strings.Repeat("A", 40) + " " + strings.Repeat("B", 10) + " DEPARTURES TO KORD"
	a := &Advisory{Number: 1, Facility: "DCC", Date: "01/15/2027", Kind: KindRoute,
		Route: &Route{Category: "ROUTE", Action: "RQD", Name: "X", IncludeTraffic: traffic}}
	out, err := Build(a)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "\nINCLUDE TRAFFIC: "+strings.Repeat("A", 40)+" \n                 "+strings.Repeat("B", 10)+" DEPARTURES TO KORD\n") {
		t.Errorf("the traffic is written\n%s", out)
	}
	back, err := Parse(out)
	if err != nil || back.Route.IncludeTraffic != traffic || !reflect.DeepEqual(back.Route.Destinations, []string{"KORD"}) {
		t.Errorf("the traffic was read back as %q (%v)", back.Route.IncludeTraffic, err)
	}
}

func TestALineIsBrokenAtSixtyEightCharacters(t *testing.T) {
	// 11 centres after the name of the scope make a line of 67
	// characters, and the next centre is on the next line after 1 space.
	a := &Advisory{Number: 7, Facility: "ORD/ZAU", Date: "01/15/2027", Kind: KindGDP, Program: &Program{Element: "ORD", ElementType: "APT", ADLTime: "1400", Mode: "UDP",
		Scope: Scope{Name: "ALL+CZY_AP", Facilities: centres}, CanadianNone: true, Rates: []int{40, 40}, Comments: ""}}
	out, err := Build(a)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(out, "\n")
	if lines[0] != "ATCSCC ADVZY 007 ORD/ZAU 01/15/2027 CDM GROUND DELAY PROGRAM" {
		t.Errorf("the header is %q", lines[0])
	}
	var scope []string
	for i, l := range lines {
		if strings.HasPrefix(l, "DEP SCOPE:") {
			scope = lines[i : i+2]
		}
	}
	if len(scope) != 2 || scope[0] != "DEP SCOPE: (ALL+CZY_AP) ZLA ZAU ZLC ZTL ZDC ZNY ZHU ZJX ZFW ZOB ZDV" || len(scope[0]) != 67 || scope[1] != " ZOA ZSE ZBW ZMA ZKC ZME ZID ZAB ZMP" {
		t.Errorf("the scope is written %q", scope)
	}
	if !strings.Contains(out, "\nCANADIAN DEP ARPTS INCLUDED: NONE\n") || !strings.Contains(out, "\nPROGRAM RATE: 40/40\n") || !strings.HasSuffix(out, "\nCOMMENTS:") {
		t.Errorf("the program is written\n%s", out)
	}
	// The word NONE for the airports of Canada is read as none, and a
	// line of a comment that has a colon stays in the comment.
	a.Program.Comments = "ARR 30L\nNOTE: BRAKING ACTION POOR"
	out, err = Build(a)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(out)
	if err != nil || !back.Program.CanadianNone || len(back.Program.Canadian) != 0 || back.Program.Comments != a.Program.Comments || len(back.Program.Other) != 0 {
		t.Errorf("the program was read back as %+v (%v)", back.Program, err)
	}
	// A line of exactly 68 characters is not broken.
	var b strings.Builder
	wrap(&b, "COMMENTS", strings.Repeat("A", 29)+" "+strings.Repeat("B", 28))
	if got := b.String(); got != "COMMENTS: "+strings.Repeat("A", 29)+" "+strings.Repeat("B", 28)+"\n" || len(got) != 69 {
		t.Errorf("a line of 68 characters is written %q", got)
	}
	b.Reset()
	wrap(&b, "COMMENTS", strings.Repeat("A", 29)+" "+strings.Repeat("B", 29))
	if got := b.String(); got != "COMMENTS: "+strings.Repeat("A", 29)+"\n "+strings.Repeat("B", 29)+"\n" {
		t.Errorf("a line of 69 characters is written %q", got)
	}
}

func TestATimeOfAnAdvisoryOnADate(t *testing.T) {
	// The day of the month is that of the month of the date, or of the
	// month before or after when that is nearer.
	ref := time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC)
	if got := (Time{1, 5, 59}).On(ref); !got.Equal(time.Date(2027, 1, 1, 5, 59, 0, 0, time.UTC)) {
		t.Errorf("01/0559Z on 31 December is %v", got)
	}
	if got := (Time{31, 23, 0}).On(time.Date(2027, 1, 1, 1, 0, 0, 0, time.UTC)); !got.Equal(time.Date(2026, 12, 31, 23, 0, 0, 0, time.UTC)) {
		t.Errorf("31/2300Z on 1 January is %v", got)
	}
	if got := (Time{23, 18, 0}).On(time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)); !got.Equal(time.Date(2026, 12, 23, 18, 0, 0, 0, time.UTC)) {
		t.Errorf("23/1800Z on 23 December is %v", got)
	}
	// February has no day 31: the nearest month that has one is taken.
	// 31 January is 25 days before 25 February, and 31 March is 34 days
	// after it.
	if got := (Time{31, 0, 0}).On(time.Date(2027, 2, 25, 0, 0, 0, 0, time.UTC)); !got.Equal(time.Date(2027, 1, 31, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("31/0000Z on 25 February is %v", got)
	}
	if tm := TimeOf(time.Date(2026, 7, 9, 21, 30, 0, 0, time.UTC)); tm.String() != "09/2130Z" || tm.Compact() != "092130" {
		t.Errorf("9 July 2130 is written %q and %q", tm.String(), tm.Compact())
	}
	if (Time{}).String() != "" || !(Period{}).IsZero() || (Period{}).String() != "" {
		t.Error("the zero time is written")
	}
}

func TestWhatIsNotAnAdvisory(t *testing.T) {
	if !Looks("\nATCSCC ADVZY 082 MSP/ZMP 12/23/2026 CDM GROUND DELAY PROGRAM\n") || Looks("-TITLE SAM\n-ARCID AMC101") || Looks("") {
		t.Error("Looks")
	}
	for text, part := range map[string]string{
		"":                 "no advisory",
		"CTL ELEMENT: MSP": "header",
		"ATCSCC ADVZY 082 MSP/ZMP 12/23/2026 CDM GROUND DELAY PROGRAM\nELEMENT TYPE: APT":                                  "names no element",
		"ATCSCC ADVZY 082 MSP/ZMP 12/23/2026 CDM GROUND DELAY PROGRAM\nCTL ELEMENT: MSP\nPROGRAM RATE: 20/X":               "PROGRAM RATE",
		"ATCSCC ADVZY 082 MSP/ZMP 12/23/2026 CDM GROUND DELAY PROGRAM\nCTL ELEMENT: MSP\nADL TIME: 26Z":                    "ADL TIME",
		"ATCSCC ADVZY 090 ASE/ZDV 12/23/2026 CDM GROUND STOP\nCTL ELEMENT: ASE\nGROUND STOP PERIOD: 23/1855Z":              "GROUND STOP PERIOD",
		"ATCSCC ADVZY 090 ASE/ZDV 12/23/2026 CDM GROUND STOP\nCTL ELEMENT: ASE\nGROUND STOP PERIOD: 32/1855Z - 23/2015Z":   "GROUND STOP PERIOD",
		"ATCSCC ADVZY 090 ASE/ZDV 12/23/2026 CDM GROUND STOP\nCTL ELEMENT: ASE\nNEW TOTAL, MAXIMUM, AVERAGE DELAYS: 1 / 2": "AVERAGE DELAYS",
		"ATCSCC ADVZY 109 DCC 12/23/2026 REROUTE CANCELLATION\nREMARKS:":                                                   "names no route",
		"ATCSCC ADVZY 016 DCC 12/23/2026 ROUTE RQD\nNAME: X\nVALID: ETD 231100":                                            "VALID",
		"ATCSCC ADVZY 016 DCC 12/23/2026 ROUTE RQD\nNAME: X\nROUTES:\nORIG  ROUTE  DEST\nKTEB  >PARKE KMIA":                "no route after",
		"ATCSCC ADVZY 016 DCC 12/23/2026 ROUTE RQD\nNAME: X\nROUTES:\nKTEB >PARKE":                                         "no heading",
	} {
		if _, err := Parse(text); err == nil || !strings.Contains(err.Error(), part) {
			t.Errorf("%q: the error is %v, want one that names %q", text, err, part)
		}
	}
	for _, a := range []*Advisory{
		{Number: 1, Date: "01/01/2027", Kind: KindGS, Stop: &Stop{Element: "ORD"}},
		{Number: 1, Facility: "ORD/ZAU", Kind: KindGS, Stop: &Stop{Element: "ORD"}},
		{Number: 1, Facility: "ORD/ZAU", Date: "01/01/2027", Kind: KindGS},
		{Number: 1, Facility: "ORD/ZAU", Date: "01/01/2027", Kind: KindText},
		{Number: 1, Facility: "DCC", Date: "01/01/2027", Kind: KindRoute, Route: &Route{Name: "X"}},
		{Number: 1, Facility: "DCC", Date: "01/01/2027", Kind: KindRerouteCancel},
		{Number: 1, Facility: "DCC", Date: "01/01/2027", Kind: KindRoute, Route: &Route{Name: "X", Category: "ROUTE", Action: "RQD", Routes: []RouteLine{{Part: "FROM", Origins: []string{"TO:"}, Route: ">A"}}}},
		{Number: 1, Facility: "DCC", Date: "01/01/2027", Kind: KindRoute, Route: &Route{Name: "X", Category: "ROUTE", Action: "RQD", Routes: []RouteLine{{Origins: []string{"KJFK"}, Destinations: []string{"DEST"}, Route: ">A"}}}},
		{Number: 1, Facility: "DCC", Date: "01/01/2027", Kind: KindRoute, Route: &Route{Name: "X", Category: "ROUTE", Action: "RQD", Routes: []RouteLine{{Part: "VIA", Origins: []string{"KJFK"}, Route: ">A"}}}},
	} {
		if out, err := Build(a); err == nil {
			t.Errorf("%+v was written as %q", a, out)
		}
	}
}

func TestTheRestrictionsThatWereRead(t *testing.T) {
	var rows []Restriction
	for i, l := range strings.Split(strings.TrimSpace(read(t, "restrictions.txt")), "\n") {
		c := strings.Split(l, " | ")
		if len(c) != 5 {
			t.Fatalf("row %d has %d cells", i, len(c))
		}
		if i > 0 {
			rows = append(rows, ParseRestriction(c[0], c[1], c[2], c[3], c[4]))
		}
	}
	if len(rows) != 7 {
		t.Fatalf("%d rows", len(rows))
	}
	// 3 of the 7 rows are miles-in-trail restrictions.
	var mit []int
	for i, r := range rows {
		if r.MIT != nil {
			mit = append(mit, i)
			if r.MIT.String() != r.Text {
				t.Errorf("row %d is written %q, want %q", i, r.MIT.String(), r.Text)
			}
		}
	}
	if !reflect.DeepEqual(mit, []int{3, 5, 6}) {
		t.Fatalf("the miles-in-trail rows are %v, want 3, 5 and 6", mit)
	}
	want := &MilesInTrail{Airports: []string{"SFO"}, Via: "INYOE", Miles: 20, From: "0010", To: "0700", Requesting: "ZOA", Providing: "ZLC"}
	if r := rows[6]; !reflect.DeepEqual(r.MIT, want) || r.Requesting != "ZOA" || r.Providing != "ZLC" || r.Start != "12/25/2026 0010" || r.Stop != "12/25/2026 0700" {
		t.Errorf("the last row is %+v %+v, want %+v", r, r.MIT, want)
	}
	if m := rows[5].MIT; m.Miles != 10 || m.Via != "SERFR" || m.Providing != "ZLA" {
		t.Errorf("row 5 is %+v", m)
	}
	if m := rows[3].MIT; m.Miles != 20 || !m.PerAirport || !reflect.DeepEqual(m.Airports, []string{"MMAN", "MMIO", "MMMY"}) || m.Via != "MMAN,MMIO,MMMY" || m.From != "2200" {
		t.Errorf("row 3 is %+v", m)
	}
	// A restriction with no airport before the miles, with no miles, or
	// with other words after them is not read as miles-in-trail.
	for _, text := range []string{"20MIT 0010-0700", "SFO INYOE 0MIT 0010-0700", "SFO INYOE 20MIT JETS ONLY", "SFO VIA INYOE 20MIT", "APREQ LAX to SAN 1400-0600 SCT:LAX"} {
		if m, ok := ParseMIT(text); ok {
			t.Errorf("%q was read as %+v", text, m)
		}
	}
	if m, ok := ParseMIT("EWR 30MIT"); !ok || m.Via != "" || m.Miles != 30 || m.String() != "EWR 30MIT" {
		t.Errorf("EWR 30MIT was read as %+v", m)
	}
}
