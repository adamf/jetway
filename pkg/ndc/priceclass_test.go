package ndc

import (
	"strings"
	"testing"
	"time"

	"github.com/adamf/jetway/pkg/pnr"
)

// brandedOrder is an OrderCreateRQ written by hand. Its 1 item has a
// fare component that refers to the price class with the key PC2, and
// the message's list has 2 price classes: PC1 with the code LIGHT and
// PC2 with the code flex.
const brandedOrder = `<?xml version="1.0" encoding="UTF-8"?>
<OrderCreateRQ xmlns="http://www.iata.org/IATA/EDIST">
  <Party><Sender><TravelAgencySender><AgencyID>LON1A2B</AgencyID></TravelAgencySender></Sender></Party>
  <Query>
    <Passengers>
      <Passenger ObjectKey="T1"><PTC>ADT</PTC><Name><Surname>example</Surname><Given>pat</Given></Name></Passenger>
    </Passengers>
    <OrderItems>
      <OfferItem>
        <OfferItemID Owner="LH">1</OfferItemID>
        <OfferItemType><DetailedFlightItem refs="T1">
          <OriginDestination><Flight>
            <SegmentKey>LH900</SegmentKey>
            <Departure><AirportCode>FRA</AirportCode><Date>2026-12-20</Date><Time>09:15</Time></Departure>
            <Arrival><AirportCode>LHR</AirportCode><Time>10:00</Time></Arrival>
            <MarketingCarrier><AirlineID>LH</AirlineID><FlightNumber>900</FlightNumber></MarketingCarrier>
            <ClassOfService><Code>K</Code></ClassOfService>
          </Flight></OriginDestination>
        </DetailedFlightItem></OfferItemType>
        <FareDetail><FareComponent>
          <FareBasis><FareBasisCode><Code>KFLX</Code></FareBasisCode><RBD>K</RBD></FareBasis>
          <PriceClassRef>PC2</PriceClassRef>
        </FareComponent></FareDetail>
      </OfferItem>
    </OrderItems>
    <DataLists><PriceClassList>
      <PriceClass PriceClassID="PC1"><Name>Economy Light</Name><Code>LIGHT</Code></PriceClass>
      <PriceClass PriceClassID="PC2"><Name>Economy Flex</Name><Code>flex</Code>
        <Descriptions><Description><Text>Baggage in hold: 1 Piece.</Text></Description></Descriptions>
      </PriceClass>
    </PriceClassList></DataLists>
  </Query>
</OrderCreateRQ>`

// An order's item names its price class by reference. The record's
// segment has the code of that price class as its brand: PC2 is FLEX.
// A reference that names no price class of the message is no brand.
func TestAnOrdersPriceClassIsTheSegmentsBrand(t *testing.T) {
	m, err := ParseOrderCreate([]byte(brandedOrder))
	if err != nil {
		t.Fatal(err)
	}
	if len(m.PriceClasses) != 2 || m.PriceClasses[1].Name != "Economy Flex" || len(m.PriceClasses[1].Texts()) != 1 || m.PriceClasses[1].Texts()[0] != "Baggage in hold: 1 Piece." || m.PriceClasses[0].Texts() != nil {
		t.Fatalf("the price classes were read as %+v", m.PriceClasses)
	}
	rec, err := m.ToRecord(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.Segments[0].Brand; got != "FLEX" {
		t.Errorf("the segment's brand is %q, want FLEX", got)
	}
	m2, err := ParseOrderCreate([]byte(strings.Replace(brandedOrder, "<PriceClassRef>PC2", "<PriceClassRef>PC9", 1)))
	if err != nil {
		t.Fatal(err)
	}
	rec, err = m2.ToRecord(time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if got := rec.Segments[0].Brand; got != "" {
		t.Errorf("a reference to no price class gave the brand %q", got)
	}
}

// An order view has a fare component with a reference for each segment
// that has a brand, and lists each price class 1 time. 2 segments in FLEX
// and 1 in a brand that the caller's list does not have give 2 price
// classes. A record with no brand has no fare detail and no list.
func TestAnOrderViewHasThePriceClassOfEachBrand(t *testing.T) {
	depart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	seg := func(ref int, num, class, basis, brand string) pnr.Segment {
		return pnr.Segment{Ref: ref, Type: pnr.SegmentAir, Carrier: "LH", FlightNum: num, Class: class, FareBasis: basis, Brand: brand,
			Depart: depart, Board: "FRA", Off: "LHR", Status: "HK", Seats: 1}
	}
	rec := &pnr.PNR{RecordLocator: "ABC23D", Status: pnr.StatusOpen,
		Passengers: []pnr.Passenger{{Ref: 1, Surname: "EXAMPLE", Given: "PAT"}},
		Segments:   []pnr.Segment{seg(1, "0900", "K", "KFLX", "FLEX"), seg(2, "0901", "V", "VFLX", "FLEX"), seg(3, "0902", "V", "VPLS", "PLUS")}}
	classes := []PriceClass{NewPriceClass("PC2", "Economy Flex", "FLEX", "a checked bag: included")}
	out, err := BuildOrderViewWith(rec, "1J", classes)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	for want, n := range map[string]int{
		"<PriceClassRef>PC2</PriceClassRef>":   2,
		"<PriceClassRef>PLUS</PriceClassRef>":  1,
		`<PriceClass PriceClassID="PC2">`:      1,
		`<PriceClass PriceClassID="PLUS">`:     1,
		"<Name>Economy Flex</Name>":            1,
		"<Code>FLEX</Code>":                    1,
		"<Name>PLUS</Name>":                    1,
		"<Text>a checked bag: included</Text>": 1,
		"<Code>KFLX</Code>":                    1,
		"<RBD>K</RBD>":                         1,
		"<RBD>V</RBD>":                         2,
		"<DataLists>":                          1,
		"<PassengerList>":                      1,
		"<PriceClassList>":                     1,
		"<FareDetail>":                         3,
		"<PriceClass PriceClassID=":            2,
		"<Descriptions>":                       1,
	} {
		if got := strings.Count(s, want); got != n {
			t.Errorf("the order view has %q %d times, want %d:\n%s", want, got, n, s)
		}
	}
	// The view reads back as the record wrote it.
	plain, err := BuildOrderView(&pnr.PNR{RecordLocator: "ABC23D", Status: pnr.StatusOpen,
		Passengers: rec.Passengers, Segments: []pnr.Segment{seg(1, "0900", "K", "KOW", "")}}, "1J")
	if err != nil {
		t.Fatal(err)
	}
	for _, not := range []string{"FareDetail", "PriceClass"} {
		if strings.Contains(string(plain), not) {
			t.Errorf("a record with no brand has %s in its order view:\n%s", not, plain)
		}
	}
}
