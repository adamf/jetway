# Wire formats

This document states what is implemented, how far, and where the shipped
behaviour is a profile rather than a specification.

## Type B (`pkg/typeb`)

Type B is the teletype envelope that the SITA and ARINC store-and-forward
networks carry.

```
ZCZC ABC1234                 optional network start-of-message and channel
QU LHRRMBA NYCRMAA           priority code, then 7-character TTY addresses
.LONXX1A 121430              origin address and DDHHMM time group
                             optional blank line
SS                           message text
BA0175Y15JUNLHRJFKNN1
NNNN                         optional network end-of-message
```

The package implements:

- Priority codes, with the common set named and unknown codes flagged.
- Addresses as `LLLDDCC`, which is location, department and company. The
  parser accepts alphanumeric designators such as `1A`. It accepts
  non-conventional addresses with a diagnostic rather than a rejection.
- Address blocks wrapped across several lines. A line is part of the address
  block when every token on the line parses as an address.
- Origin line with day-and-time group and trailing tokens such as relay
  signatures or sequence numbers.
- `ZCZC`/`NNNN` framing and stray transport control characters.
- The `CharsetITA2` and `CharsetIA5` character repertoires. `CharsetITA2` is
  conservative and `CharsetIA5` is wider. The package validates text against
  them on egress, and they are available for sanitising relayed text.
- Line-length limits on encode. The encoder wraps address lines and never
  splits an address.
- The size limits that IATA's Type B whitepaper states: 60 lines of 63
  characters *and* under 4 KB for the whole message. The line limits do not
  imply the byte limit. A long message with a distribution list passes the
  line checks and still exceeds 4096 bytes. The encoder therefore checks the
  byte limit separately, against the bytes that go on the wire.
- `PDM`, the possible-duplicate indicator. The parser reads it from either the
  origin line or a header line of its own, and the encoder writes it to the
  origin line. The whitepaper describes it as a message header indicator and
  does not state its position. Both positions are therefore accepted.
  `MarkPossibleDuplicate` stamps it onto bytes that are already encoded.
  `pkg/egress` uses this to mark a retransmission without regenerating a
  message that the partner has already received.

Parsing is lenient by design. Diagnostics record every deviation. The only
hard failure is input with no content.

**Encode is not the inverse of Parse.** Parse normalises whitespace. A round
trip of a non-conforming message therefore produces a conforming message. Use
`Message.Raw` for audit and replay. Do not use a re-encode.

Encode guarantees that it never emits a frame that reads back as a different
message. `FuzzRoundTrip` tests this guarantee. The fuzzer found these 3
defects, all with the same cause. In each, the decoder depended on its own
output:

- An address long enough to overflow a line on its own made the encoder write
  a blank line into the address block. A blank line ends the header. The next
  address and the origin line therefore came back as message text.
- The next reader read text whose last line was `NNNN` as end-of-message
  framing. Unframed output now refuses such text rather than losing a line.
- Trailing whitespace-only lines survived Parse, but the reader on the other
  side of an encode stripped them. Parse now drops them. The parsed form is
  therefore the canonical form.

## CONTRL (`pkg/edifact`)

CONTRL is the UN/EDIFACT syntax and service report. It is the receipt that a
partner is owed for an interchange. It is also the only standard way to tell a
partner that their syntax was wrong.

CONTRL is the one message here whose conformance can be checked. The UN
publishes the UNSM definition. The segment table (UCI, UCF, UCM, UCS, UCD)
comes from that definition. So do the action codes in data element 0083 and
the whole syntax error list in 0085. None of them is inferred.

The package implements:

- `Check`, which turns the decoder's own diagnostics into a report. The
  mapping onto 0085 is partial by design. Only faithful mappings are listed.
  Anything else becomes 18, *unspecified error*, which the standard provides
  for this case. Claiming a code that we cannot justify would be worse than
  reporting that we do not know which code applies.
- `Receipt` for action 8. Action 8 states that the interchange arrived and
  states nothing about its syntax.
- Building and parsing at all 5 reporting levels, including the component
  position in S011. The component position distinguishes "this element is
  wrong" from "the second half of this composite is wrong".
- Consuming a partner's CONTRL and matching it to the interchange that it
  acknowledges. For this reason, outbound interchanges are indexed by their
  control reference.

By default, the gateway honours UNB 0031, the sender's own acknowledgement
request. A per-link policy overrides the default. The policy values are
`always`, `errors` and `never`.

## Ticket control (`pkg/padis`)

`TKCREQ` and `TKCRES` are the interline half of electronic ticketing. One
carrier issues a ticket, and the passenger flies on another carrier's
aircraft. The operating carrier must be able to tell the issuing carrier what
became of the coupon.

**The segments are a profile, and the codes are a specification.** The PADIS
message directories are paid and were not bought. The layout here is
therefore inferred. `TKT` carries the document number. `CPN` carries the
coupon number and status. The `MSG`, `ORG`, `RCI` and `TIF` segments are the
ones that the reservation messages already use.

The coupon status vocabulary is *not* inferred. IATA publishes it in the free
Airline Guide to EMD Implementation. `pkg/pnr` takes the 16 indicators in 3
classes, open, interim and final, from that guide. An earlier version of this
repository guessed that list and had it wrong in 3 places. It invented `N`,
mislabelled `X`, and omitted `Y` and `G`.

The gateway uses ticket control as follows:

- On issuance, the gateway tells each operating carrier that a document now
  covers its segment. A teletype link has no equivalent message. The gateway
  therefore cannot tell a carrier on such a link. The gateway places a
  divergence item for that carrier, because a ticket that the operating
  carrier does not know about exists only on this node.
- An inbound request applies a coupon status change and answers. The gateway
  refuses 3 changes. **A carrier may only touch a coupon that covers a
  segment it operates**. If any partner could move any coupon, the document
  would have no value. A status that is not in the published list is not
  set. A coupon that is already at a final status cannot move, because no
  follow-up is permitted on a final coupon. A request that gives a coupon
  the status that it has changes nothing and is not refused.
- A link that names no carrier is a network. The carrier of a request that
  comes down such a link is the sender of its interchange, and the answer is
  addressed to that carrier.
- The node counts the requests that it sent and that have no response yet,
  by the party (`Gateway.TicketControlAwaited`). A deployment that takes
  records away on a schedule waits for the count first. A party that is
  recording a request when its record goes cannot record it.
- A refusal travels in `ERC`. The gateway uppercases the reason to fit UNOA,
  which has no lowercase. If the gateway dropped the reason to make the
  message encode, the partner would not learn why it was refused.

### The coupons at the airport (`pkg/gateway`)

A carrier's own departure control changes the coupons of the passengers that
it handles. `Gateway.ChangeCoupons` is its path. It takes a record, a flight
as departure control names it, and the ticket numbers that departure control
has with the new status of each. `Gateway.AirportCoupons` takes the
passengers of a departure as `pkg/dcs` returns them, and gives each coupon the
status of `CouponStatusFor`.

Both paths ask 1 function, `moveCoupon`, which change is allowed: the path of
a ticket control message and the path of the node's own departure control.
The record is written once for the passengers of 1 flight, with 1 event. If
another writer changed the record first, the gateway reads it again and makes
the change on the newer record, 5 times at the most. A call that changes
nothing writes nothing. The bus has an event of the type `coupon` for each
write. It has no `pnr` event, because a `pnr` event carries a copy of the
record.

Departure control has the ticket number from its name list, and a reissue
after the list makes that number old. The gateway therefore takes the flight
to say which coupon it is. When the coupon of the document was exchanged, the
coupon is the one of the document that was issued in exchange.

The table gives the status of a coupon at each step. The second column is a
ticket of the carrier that flies the leg, and it is also the flying carrier's
own copy of another carrier's ticket. The third column is the document at
the carrier or the system that issued it, when that is another party.

| Step | The flying carrier's record | The issuer's document | Source |
| --- | --- | --- | --- |
| The sale | `O` open | `O` | The indicator: IATA's Airline Guide to EMD Implementation |
| Check-in accepts the passenger | `C` checked in | `A` airport control | Travelport's table of statuses gives the 2 meanings. The help text that the blog reproduces has a ticket that BA validated with a coupon under AF's airport control. That the issuer hears `A` at check-in, and not `C`, is common practice as this project knows it |
| The passenger boards | `L` lifted | `A` | Travelport's table: the passenger has boarded |
| The flight leaves | `F` flown | `F` | Travelport's table: the journey is completed. That the door sets it is common practice as this project knows it |
| The passenger does not come | `O`, and then `S` suspended or `R` refunded by `Gateway.NoShow` | `O` | Delta's agency page on its no-show policy: a later process of the carrier suspends the coupon, and until then it is open |
| The passenger is offloaded or denied boarding after check-in | `O` | `O` | Travelport's page on British Airways, and Delta's agency page on a checked-in coupon: the coupon goes from checked in to open. Denied boarding as an offload is common practice as this project knows it |
| The flight is cancelled after check-in | `O` | `O` | Common practice as this project knows it: departure control takes each passenger off |
| The flight is put back | `O`, and check-in begins again | `O` | It follows from the rows above |

The pages were read on 24 December 2026:

- Travelport, "Electronic ticketing":
  `support.travelport.com/webhelp/formats/Content/DocProd/Eticket.htm`
- Travelport, "Electronic tickets":
  `support.travelport.com/webhelp/smartpointcloud/Content/Learn/15IssueDocs/Etickets.htm`
- Delta Professional, "Cancel Ticket Coupon Check-in Status" and "No Show
  Policy", under
  `pro.delta.com/content/agency/us/en/policy-library/reservations-and-ticketing/`
- Intelisys, "Check and Display ET Coupon status in ameliaCheckin":
  `intelisysaviation.atlassian.net/wiki/spaces/SDD/pages/9536814`. A
  departure control system sends a ticket control request when it checks a
  passenger in.
- A blog, "How to understand e-ticket coupon":
  `gdsmastery.blogspot.com/p/how-to-understand-e-ticket-coupon.html`. It
  reproduces a distribution system's help text on the statuses. The text
  says that a coupon is exchanged or refunded from `O`, and that the
  functions on a coupon at `A`, `C`, `I` or `L` are for the airline that
  has airport control of it.

Each page was read through a tool that gives a summary of the page, and
not as its source.

IATA Resolution 722 and its attachments were not read: they are paid. The
gateway does not set 2 statuses that a carrier can use here. `I` (irregular
operations) is in Travelport's table for a carrier that keeps control of a
coupon past the usual 48 hours. `G` is a coupon that was exchanged against a
flight interruption manifest. A caller can set each of them with
`ChangeCoupons`.

### A flight that another carrier sells (`pkg/gateway`)

A carrier can sell a flight under its own number that another carrier
flies. The carrier that sells holds the passenger's booking under its own
flight number. The carrier that flies holds the same passenger under its own
flight number, in a record of its own with its own locator. A blog at
`phptravels.com/blog/codeshare-flights` says so: the 2 records are
separate, and each has its own locator. It was read on 25 December 2026,
through a tool that gives a summary of the page.

In this gateway the carrier that sells keeps the 2 in 1 record.
`pnr.Segment.LegOf` marks a segment as the operating leg of another: the
same flight, under the number of the carrier that flies it. `AddSegment`
makes the leg and asks that carrier for it.

- A document that covers the segment as it was sold is passed on to the
  carrier of the leg, as a coupon for the leg. On an EDIFACT link it is a
  ticket control request. On a teletype link it is an SSR TKNE that names
  that carrier's own flight. The carrier then has the document in its
  record, with the carrier that sold as the party that advised it.
- The advice goes when the carrier that flies has the record: when it has
  confirmed the leg. A document that comes before that is passed on when the
  carrier answers.
- The carrier of the leg may change the coupon of the segment that was
  sold. Its departure control tells the carrier that sold, as for any
  document that another party advised.
- A node that is told what became of a coupon of a document that a third
  party advised tells that party. The word goes from the carrier that flies
  to the carrier that sold, and from there to the system that issued the
  document.

That a carrier that sells a flight tells the carrier that flies it the
ticket number, with an SSR TKNE in a booking message, is common practice as
this project knows it. No public page with that rule could be opened. A page
of Cathay Pacific for agents on its SSR TKNE policy was found in a search,
and the tool could not open it. The message in which the operating carrier's
word goes on to the issuer is this gateway's own choice: the ticket control
request that it uses between any 2 parties.

### A passenger who does not come (`pkg/gateway`)

Departure control gives back the coupon of a passenger who does not fly, and
the coupon is open. The carrier's reservation system then does what the
carrier's tariff says. `Gateway.NoShow` is that process for 1 record and 1
flight. The caller names the passengers who did not come by their ticket
numbers, as departure control has them, and counts them.

| What | The rule | Source |
| --- | --- | --- |
| The later flights of the booking | When no passenger of the record came, each later segment is cancelled. A seat of the node's own carrier goes back to its inventory, and a carrier that flies a later segment is sent the cancellation | The tariff rule that the Canadian Transportation Agency quotes in Decision No. 136-C-A-2021: "If a passenger fails to occupy space which has been reserved for him/her, the carrier will cancel all other reservations held by such passenger for continuing or return space." |
| The coupons that the passenger did not use | `S` suspended: the coupon of the flight that left, and the coupons of the cancelled segments | Delta's page for agents on its no-show policy: the unused coupons get the status SUSP, and a coupon at that status has no further value |
| A fare that has a refund | `R` refunded, when the caller says so with `NoShowOptions.Refund` | The same decision: the Agency found that the carrier cancelled the later flights properly, and that it owed the refund of the unused part under the refund rule of its tariff. Delta's page says that Delta keeps the value of a refundable ticket too, for tickets issued from 8 October 2025: the rule is the carrier's |
| A carrier that keeps the later flights | `NoShowOptions.Keep` leaves the later segments | The carrier's own choice. No page was read for a carrier that keeps them |

The pages were read on 25 December 2026, through a tool that gives a
summary of the page and not its source:

- Canadian Transportation Agency, Decision No. 136-C-A-2021:
  `portail-portal.otc-cta.gc.ca/en/decisions-determinations/136-c-a-2021`
- Delta Professional, "No Show Policy", updated 18 December 2025:
  `pro.delta.com/content/agency/us/en/policy-library/reservations-and-ticketing/no-show-policy.html`

These are not built, and no page was read for them. A record whose party
came in part is not divided: its later segments stand for the whole party.
The system that holds a booking is not told that a carrier cancelled a
segment of it: the gateway has no message from a carrier to the holder of a
booking for that. A document that another party issued is not changed, and
that party is not told that its passenger did not come. A suspended coupon is
an interim status in IATA's list, and this gateway has no function that opens
it again.

A document that another party issued is on the record as that party advised
it, and `pnr.Ticket.AdvisedBy` names the party. The gateway tells that party
what became of the coupon with a `TKCREQ`: `A` when departure control takes
the coupon, the final status, and `O` when the coupon is given back. It does
not send each step between. A party that cannot be told is a divergence on
the queue: the party has no link, or its link is a teletype link. Ticket
control is an EDIFACT message, and a teletype link has no message for the
status of a coupon.

`Refund` and `Exchange` take an open coupon and no other. A coupon that is
checked in, lifted or flown is not refunded and not exchanged. Travelport's
table allows a refund and an exchange of a coupon under airport control, and
this gateway does not: the help text of the blog asks for `O`. `Exchange` gives the new document a coupon for each
live segment that the passenger has no standing coupon for: a flown leg
stays on the old document.

## EMD (`pkg/pnr`, `pkg/gateway`)

An electronic miscellaneous document (EMD) is the same artefact as a ticket in
every respect that this node handles. Those respects are number format, coupon
structure, status vocabulary and conjunction rules. An EMD differs from a
ticket in what a coupon buys. A coupon can buy excess baggage, a meal, a
residual balance or an airport service. The EMD replaced the paper MCO.

Every assertion here comes from IATA's free Airline Guide to EMD
Implementation, or from Resolution 722f as that guide summarises it. Where the
guide points at a paid document, this package carries the structure and not
the contents. The sub-code list is one such document, and ATPCO holds it.

There are 2 types, and the difference between them is structural:

- **EMD-A** is associated. Its value coupons are attached to flight coupons
  and lifted with them. Every coupon must name a segment that is ticketed.
- **EMD-S** is standalone and names no segment.

The package refuses a document whose type and coupons disagree. A document
that claims to be standalone and carries an association makes 2 contradictory
statements about itself.

The package enforces these rules, and each rule has a source. Each document
has one reason-for-issuance code from the 7 published groups. Each coupon has
a sub-code, because a coupon without one records a fee without recording its
purpose. Neither print status is allowed, because an EMD is never printed. A
document has at most 4 coupons, and a conjunction set has at most 4
documents.

Association has one main effect. **When a flight coupon reaches a final
status, the value coupons attached to it are lifted with it.** A passenger who
flies has used the meal that they paid for. A document that stays open behind
a flown flight is revenue that nobody accounts for. Disassociation breaks that
link for one coupon. For example, a passenger checks in without the excess
baggage that they paid for, and that one coupon needs detaching while the
document stands.

Coupon status travels over the same ticket control messages as a flight
ticket, because the guide states that the indicators are the same. The guide
names a *System Update* request for the association itself and does not give
its EDIFACT form. This package therefore cannot check whether a carrier
expects a distinct message for the association. Association is recorded
locally, and the carrier is advised over ticket control.

**Not implemented:** originating a refund or an exchange. A carrier can report
either, and this node records the report. Producing a refund or an exchange is
a fares operation. It is out of scope by the same rule that keeps NDC shopping
out.

## Divide advisories (`pkg/padis`)

A divide advisory tells a partner that a booking has become 2 bookings.

The interline divide *procedure* is in AIRIMP, which is paid, but the way
PADIS **represents** a split is public. That was enough to build the EDIFACT
half. IATA's free PNRGOV implementation guide documents the group that carries
a split (§5.6). The group holds an `EQN` that gives the number of passengers
split from or to a record. The group also holds the `RCI` segments that name
the records involved. The guide specifies the `RCI` composite too.

The segment vocabulary therefore has a source, and the message shape is a
profile. That is the same standing as the reservation messages beside it. One
field is left empty on purpose. The reservation control type in `RCI` takes a
code from the PADIS codeset directory, which is paid. Guessing which value
means "the other half of a division" would be worse than omitting a
conditional element.

The package recognises a division by an `EQN` beside more than one `RCI`. The
guide places `EQN` in the split group and nowhere else in a reservation
message. Without that test, every ordinary request would look like a division.

**Teletype partners are still not advised.** The free AIRIMP table of contents
names the message at §3.7.10, *Divided PNR Message (DVD)*, with a procedure
chapter at §3.4. Its element layout is behind the paywall. The 2 available
substitutes are both wrong. Selling the child again double-books, and
cancelling and then reselling risks losing the seats. Those carriers keep
holding one record, and every division places an item on the divergence queue.

## SSM and ASM (`pkg/ssim`)

SSM and ASM are schedule messages over Type B. The Standard Schedules Message
(SSM) describes a repeating schedule. The Ad hoc Schedule Message (ASM)
describes single flights.

**This package is a profile.** IATA's Standard Schedules Information Manual
defines SSM and ASM, and the manual is paid and was not bought. The vocabulary
and the shape are public. The public parts are the action identifiers that
each message type uses, and the order of message identifier, time mode,
action, flight, period and legs.

The field layout within those lines is inferred. The package is therefore an
extensible recogniser set in the same sense as `pkg/airimp`. Unrecognised
lines are kept verbatim.

The 2 action sets differ. `RIN` and `RRT` are ad hoc concepts. `SKD` and
`REV` are period concepts. The decoder flags an action from the wrong set and
still decodes it.

The gateway matches a schedule message against held records by flight *and*
date. It raises a task for each affected segment. A cancellation for one day
that matched on the designator alone would affect everyone booked on that
flight number all season.

## NDC orders (`pkg/ndc`)

`pkg/ndc` implements the IATA New Distribution Capability (NDC) order messages
over HTTP. The messages are `OrderCreateRQ`, `OrderRetrieveRQ`,
`OrderCancelRQ`, and the `OrderViewRS` that answers them.

The package implements orders and does not implement shopping. An NDC order
maps onto the record that this gateway already keeps. An offer is a priced
item, pricing needs fares, and fares are out of scope. The boundary works
because an `OrderCreateRQ` can carry its flights inline in
`DetailedFlightItem`. It does not have to carry them only as a reference to an
offer. The gateway refuses an `OrderCreateRQ` that names only an offer, and
the refusal states the reason.

The package implements the EDIST generation, namespace
`http://www.iata.org/IATA/EDIST`. The 17.2 and 18.1 schemas use this
namespace, and most carrier endpoints still expose it. The schemas are
published. Unlike the teletype side, this layer can therefore be checked. The
package unwraps SOAP envelopes. Plain XML works too.

The gateway turns orders into ordinary bookings and runs them through the same
pipeline as every other booking. That pipeline includes availability, free
sale, carrier messaging and queues. There is no parallel path, because a
parallel path would need to be kept in step.

**The gateway refuses payment card details before capture.** The gateway's
first rule is that raw bytes are made durable before anything interprets them.
A primary account number must never be written to a message log that has no
encryption at rest. Both rules cannot hold at once. The gateway therefore
rejects a payload that carries a card number before capture, with a `422`.

### The price class of an order

An order can name the brand of a fare. The 17.2 schema calls it a price
class. IATA's guidance for the standard says that a price class "can be
used to convey branding related to e.g, Branded Fares / Fare Families", and
that a fare component is associated to a price class by reference. Iberia's
public documentation of its 17.2 messages gives the structure:

```
PriceClassList > PriceClass[@PriceClassID] > Name, Code,
                 Descriptions > Description > Text
OrderViewRS/Response/Order/OrderItems/OrderItem/FareDetail/FareComponent/PriceClassRef
```

`ndc.BuildOrderViewWith` writes that structure. A segment that has a brand
has a fare component with its fare basis code, its booking class and a
`PriceClassRef`. The response lists each price class 1 time, with the name
and the description lines that the caller gives. The HTTP surface takes
them from the brands of the node's tariff. A segment with no brand has no
fare detail, and an order with no brand has no list.

`OrderCreateRQ` is read the same way. An item's `PriceClassRef` names a
price class of the message's own `DataLists`, and the code of that price
class is the brand of the item's segments. The request path is this
project's reading: the pages that were read show the structure in the
response. A reference that names no price class of the message is no brand.

Known limitations: the list is under `Response/DataLists`, beside the
passenger list. Iberia's page writes the path of the definition with no
`Response`. The later schemas (20.2, 21.3) name the reference
`PriceClassRefID` and make the key an element, and are not implemented.
The 18.1 schema was not read on any page.

The pages: IATA's "Price Classes"
(standards.atlassian.net/wiki/spaces/EASD/pages/574718057), and Iberia's
"PriceClassList 17.2" and "OrderViewRS 17.2"
(transform.atlassian.net/wiki/spaces/NDCDOC/pages/3968074612 and
/4093772590).

## Branded fares (`pkg/fare`, `pkg/pnr`, `pkg/gateway`)

A carrier sells 1 cabin as several products: a basic fare, a standard fare
and a flexible fare. Each product is a brand. ATPCO's Branded Fares data is
how carriers file them. ATPCO's own record layouts are licensed and were
not read. The structure here is from public pages.

| What | Where it was read |
| --- | --- |
| A brand bundles a fare with options such as "refundability and miles accrual" and "a pre-reserved seat, baggage, and meal" | ATPCO, info.atpco.net/what-is-branded-fare |
| What a brand includes is filed as optional services of the type "Z – BRANDED FARES", each with a sub code and a commercial name | ATPCO's Fare Manager help, faremanager.atpco.net, "Create and Update Services" |
| "Each brand exists as a tier in relation to other brands within an airline program." | Travelport, support.travelport.com, uAPI "Branded Fares" |
| An attribute of a brand is `Included`, `Chargeable` or `Not Offered` | Travelport, JSON Air API reference, "Full Brand Pricing" |
| A carrier's data says which fares are fares of a brand: a character of the fare basis code, the fare type code, the booking code | Delta, pro.delta.com, "New Fare Basis Code Structure" |
| A ticket's coupon has the free baggage allowance | IATA DISH 23, the coupon records that `pkg/bsp` writes |

`fare.Brand` is a brand: a carrier, a code, a name, a programme, a cabin, a
tier from 1, a free baggage allowance as a ticket prints it, and features.
A `fare.Feature` is a service with 1 of the 3 applications. The service
codes are the caller's: ATPCO's sub codes were not read. `fare.Fare.Brand`
names the brand that a fare is a fare of, so a class can have a fare for
each brand. A tariff that has brands implements `fare.Brander`.

Pricing follows the brand. `fare.Segment.Brand` is the brand that a segment
is booked in, and only a fare of that brand pays for it. A segment with no
brand takes the cheapest fare of its class, of any brand. The lowest fare
search stays in the brand that is asked for. `fare.SegmentFare.Brand` says
which brand paid. A class that has a fare, and none of the brand, is
refused as `brand not filed in the class`.

The record keeps the brand. `pnr.Segment.Brand` is the brand that the
passenger chose, and `pnr.FareComponent.Brand` the brand of each fare
component. A booking request names it for each segment. The gateway prices
the booking in that brand, and refuses a seller's quote of another brand.
When a ticket is issued, `pnr.Coupon.Baggage` has the allowance of the
segment's brand. `pkg/ancillary` already reads a passenger's brand in a
price list (`Rule.Brands`).

A passenger who is moved keeps the brand. `Gateway.AddSegment` puts the
brand of the request on the new segment. The reaccommodation of `pkg/irops`
asks for each new flight in the brand of the cancelled segment when the
same carrier sells that flight. A brand is a carrier's own product, and a
flight that another carrier sells has none.

Known limitations: a teletype or EDIFACT sell does not carry the brand. A
carrier that takes a booking from a distribution system learns the fare
from the ticket, and no ticket message here carries the fare basis code.
The settlement files do not yet have the coupon's allowance: the caller
that builds them sets `bsp.Segment.Baggage`.

## Groups (`pkg/pnr`, `pkg/gateway`, `pkg/pnl`, `pkg/dcs`, `pkg/padis`)

A group is 10 or more passengers who travel together. Its record is made
with a name for the group and a count of seats, and with no passenger.
The names are added afterwards. The structure here is from public pages.

| What | Where it was read |
| --- | --- |
| "Ten or more passengers traveling together constitutes a group." | Travelport, Smartpoint help, "Groups" |
| A group record is made with a group name and a count, `N.G/10WASHINGTON TOUR`. Names are added afterwards, and "the number against the group name is decreased". | The same page, and Travelport's format guide, "Name Field" |
| "When a group booking is created a GRPS SSR is automatically transmitted to the airline at end transaction." | Travelport's format guide, "Name Field" |
| `GRPS` is "Passengers traveling together using a common identity", and `GRPF` is "Group fare, specify fare code" | A public list of Amadeus service request codes, gdshelp.blogspot.com |
| A name of a name list ends with a party or group identification: a hyphen, 1 or 2 letters and the "total number of seats in the party/group", as in `2DOE/JACKMR/JANEMS-C3` | A public reproduction of the data element directory for passenger messages, wiki.aviabit.ru |
| `.C/` is the corporate or group name element of a name list, `.C/CARNAVAL/TOUR/ONE` | The same page |
| For seats that are blocked with no name "the surname is shown as ZZ preceded by number of seats to be blocked", `7ZZ/STCR-A8` | The same page |
| A PNRGOV record of "a group booking with no individual names" has `TIF+SEETHE WORLD:G` | The TIF segment of the open source GTAS parser, github.com/redpine42/GTAS |

`pnr.Group` is the group of a record: its name, and the seats that it
holds. `PNR.Unnamed` is the seats that have no passenger's name yet. A
record of no group has no `Group`.

A booking request with `group` is a group's. It needs no passenger. Each
segment holds the group's seats, and the record has the service request
`GRPS` with the seats and the group's name. `Gateway.NameGroup` adds the
names of passengers. Each passenger who holds a seat takes 1 of the seats
with no name, and an infant on a lap takes none. `Gateway.ReduceGroup`
gives seats back. The group, its segments and `GRPS` lose the seats, and
the node's own inventory has them to sell again. It takes no seat that a
named passenger holds, and it refuses to leave fewer than 10 seats.
Frontier's group page says that a group that is reduced to fewer than 10
passengers must cancel.

`pnl.Name` has the identification as `Group` and `GroupSeats`. Before
this version the identification was read as a part of the last given
name. `pnl.Name.GroupName` is the name of the `.C/` element.
`dcs.Passenger.Group` is the group of a passenger at the airport: the
name of the element, or the letters of the identification. Seats with
the surname `ZZ` are listed as passengers whose name is not known, as a
party count over the names given already was.

`padis.BuildPNRGOV` writes a group that has no names as a `TIF` with the
group's name and the qualifier `G`. `padis.ParsePNRGOV` reads it as a
group whose size is the seats of its flights. A group with names goes
with its names.

Known limitations: a group is booked on the node's own flights. The
element that carries a group's name in an AIRIMP message was not read on
a public page, so a group is not sent to another carrier. The free text
of `GRPS` is the group's name here. The form of that text on the wire
was not read. PNRGOV does not say how many seats of a group with some
names have none.

## Frequent flyer numbers (`pkg/pnr`, `pkg/gateway`, `pkg/airimp`, `pkg/pnl`, `pkg/dcs`, `pkg/padis`)

A passenger's number in an airline's programme travels in the record as
a service request. The structure here is from public pages.

| What | Where it was read |
| --- | --- |
| `FQTV` is "Frequent Traveler", `FQTR` "FQTV Redemption", `FQTS` "FQTV Status" and `FQTU` "Frequent traveler with upgrade and mileage accrual" | Travelport, uAPI help, "SSRs (Special Service Requests)" |
| `FQTV` is for mileage accrual and `FQTR` for a redemption | A public list of Amadeus service request codes, gdshelp.blogspot.com |
| The entry `3SSRFQTVAAHK/AA1234567`, and `3SSRFQTVUSHK/US1234567-2.1` for the second passenger | Travelport's format guide, "PNR Fields" |
| The entry `SI.SSRFQTVZZHK1/ZZ1234567891234 - JOHNSON/SAMR` | Travelport's format guide, "Manual SSRs" |
| The entry `3SSRFQTVDLHK/DL0123456789-Smith/Robert` | Delta, pro.delta.com, "SkyMiles Frequent Flyer Numbers in a Reservation" |
| A name list has `.R/FQTV AI 43211`, `.R/FQTV JD 98765432-1BAKER/JANEMRS`, `.R/FQTR JD 12345678`, and the frequent traveller element `.F/KL 123456789` | A public reproduction of the data element directory for passenger messages, wiki.aviabit.ru |
| The generic `FTI` segment has a party's name, a frequent traveller identifier and a traveller reference | stedi.com, EDIFACT D13A, segment `FTI` |
| A carrier's boarding priority rules may use "A passenger's frequent-flyer status" | 14 CFR 250.3(b), law.cornell.edu |

`pnr.FrequentFlyer` is a number: the programme's airline and the
member's number. `pnr.ParseFrequentFlyer` reads the form that a record
keeps, `BA:12345678`, the text of a request, `AA1234567`, with or without
the passenger after a hyphen, and the form of a name list, `AI 43211`.
`pnr.FrequentFlyerSSR` builds the request. `PNR.ReadFrequentFlyers` puts
the numbers of a record's requests on its passengers.

A booking request gives `frequent_flyer` for a passenger. The record
keeps the number on the passenger, and has an SSR `FQTV` for each carrier
that sells a segment. A sell passes the request on to its carrier with
the passenger's name after a hyphen when the record has more than 1
passenger, as a contact request is passed on. A message that arrives with
such a request puts the number on the passenger that it names.

`pnl.FrequentFlyerElement` writes the element of a name list, and
`pnl.ReadFrequentFlyer` reads it and the `.F/` element. The airport keeps
the request on the passenger that it names, and
`dcs.Passenger.FrequentFlyer` is the number. `padis.BuildPNRGOV` writes
each number in `FTI`, the airline and the number apart.

What a carrier does with a member is in 2 hooks of the airport.
`dcs.Station.Priority` ranks the passengers who wait for a seat with a
claim to one. The higher rank is seated first. Of 2 passengers with 1
rank the one who has waited longer is first, as before. A carrier ranks
by the tier that its own programme has for the number.
`dcs.Station.Upgrade` moves an accepted passenger into a free seat of
another cabin. While check-in is open it gives no seat that is owed to a
passenger of that cabin who has not come. The passenger's first seat is
free again, the flight has an alert `upgraded`, and
`Passenger.UpgradedFrom` is the cabin that was booked. The order of a
reaccommodation was already the caller's, in `irops.Engine.Before`.

Known limitations: the tier of a member does not travel. A page shows a
number after the member's number in an Amadeus `FQTV`, and guides to
PNRGOV and to baggage messages have a membership level. Those were seen
in search results only and were not read, so jetway neither writes nor
reads a tier. A request that names its passenger by number, `-2.1`, is
read with the number and with no passenger.

## AIRIMP (`pkg/airimp`)

AIRIMP is the reservation message grammar carried inside Type B text.

The recognised elements are flight segments, passenger names, `SSR`, `OSI`,
record locators, ticketing, contact, received-from and remarks. Anything else
becomes an `Unknown` element. The decoder preserves it verbatim with its line
number.

The segment element is the most important element:

```
BA0175Y15JUNLHRJFKNN1
│ │   │ │    │  │  │ └─ seats
│ │   │ │    │  │  └─── action or status code
│ │   │ │    │  └────── off point
│ │   │ │    └───────── board point
│ │   │ └────────────── departure date, DDMMM — no year on the wire
│ │   └──────────────── booking class
│ └──────────────────── flight number, with optional operational suffix
└────────────────────── carrier designator
```

Both the solid form and the space-separated form parse.

`Profile` is an ordered list of recognisers. To handle a carrier's private
elements without forking, clone the default profile and prepend your own
recognisers:

```go
p := airimp.Default.Clone("carrier-xx").Prepend(airimp.Recognizer{
    Name: "xx-proprietary",
    Match: func(line string) (airimp.Element, bool) { ... },
})
```

`Message.Intent()` classifies a message from its segment action codes. It does
not use a message identifier, because much interline traffic omits the
identifier.

## The passenger's contact (`pkg/pnr`, `pkg/airimp`, `pkg/padis`)

An airline that changes a flight must be able to reach the passenger. The
record carries the contact as 3 special service requests: `CTCE` for an
e-mail address, `CTCM` for a mobile phone number, and `CTCR` for a
passenger who refused to give a contact. IATA Resolution 830d has the rule
for agents. Its text and the AIRIMP element formats are paid and were not
read. The source is one public page, Delta's agency policy "Compliance With
IATA Standard of SSRCTCE/M/R Fields for Customer Contact Data".

That page gives the rule for an e-mail address:

| In the address | In the element |
| --- | --- |
| `@` | `//` |
| `_` | `..` |
| `-` | `./` |

A language can follow the contact after a slash, as an ISO 639-1 code. A
phone number has its country code. The entries on that page have the text
after the status and a slash:

```
SSR CTCE BA HK1/JOHN..SMITH//EXAMPLE.COM/EN-1SMITH/JOHNMR
SSR CTCM BA HK1/447700900123
SSR CTCR BA HK1/REFUSED
```

`pnr.EncodeContactEmail` writes an address and `pnr.DecodeContactEmail`
reads one. The substitutes do not make every address distinct: `a._b` and
`a_.b` are both written `A...B`. The encoder refuses an address that does
not read back as it was written. `PNR.ContactFor` gives the contact of 1
passenger: the requests that name the passenger, and then the requests
that name nobody, which are the booking's.

The name after the dash is this project's reading of the name association
and is not from the manual. `YY` in the airline position is in the published
entries. This project reads it as every carrier of the itinerary, and passes
such a request to each carrier that it sells to. A PADIS request names the
passenger in a second element of the `SSR` segment, as the PNRGOV guide does.

A booking request gives each passenger's contact as `email`, `mobile`,
`language` and `contact_refused`. `CTCE` and `CTCM` are personal data: the
record marks them sensitive, and the console does not show them.

Known limitations: a contact that makes a line of more than 63 characters
is not passed on in a teletype sell. The rule of AIRIMP for an element
that is longer than a line was not read.

## Notices to passengers (`pkg/notify`)

`notify.Notifier` takes a record and an event on 1 of its segments:
cancelled, retimed, moved to other flights, or put back. It makes 1 notice
for each contact of the record, as a text message or an e-mail. The notice
names the passengers whom it is for. A booking of 4 with 1 address has 1
notice for the 4, and a passenger with a contact of their own has their
own. A notice has the facts as data and as a plain text in English. The
notifier hands each notice to a sink. `LogSink` writes a line to a log with
the contact hidden. `HTTPSink` posts the notice as JSON to a URL. The
package sends no e-mail and no text message.

A passenger is told a thing once. The notifier keeps what each passenger
was last told of each flight. A notice does not name a passenger to whom
the event says nothing new, and a contact with no such passenger has no
notice. The notifier records each passenger whom it could not reach, with
the reason: no contact, refused, or not delivered.

The gateway calls the notifier when a schedule message touches a booking:
`CNL`, `TIM` and `RIN`. The reaccommodation engine calls it when it moves
a booking, and `Reaccommodate` calls it for a booking that it could not
move. A gateway or an engine with no notifier tells nobody. In `jetwayd`
the `notify:` block of the configuration names the sink:

```yaml
notify:
  sink: http            # or log
  url: https://notices.example.com/send
  headers:
    X-Key: $NOTICE_KEY  # read from the environment
```

No standard sets how an airline makes a notice. The channel and the texts
are defaults. A passenger with both contacts has a text message when the
flight leaves on the day of the event or the day after. The passenger has
an e-mail when the flight leaves later.

## A schedule change in an agent's booking (`pkg/gateway`, `pkg/rescode`, `pkg/irops`)

An airline that cancels or retimes a flight changes the status of the
segment in each booking that a distribution system holds. The system puts
the booking on a queue of the agency. The agent tells the customer, and
then accepts the change, asks for another flight, or cancels. Each step
was read on a public page.

| Step | Page |
| --- | --- |
| `TK` is "Schedule Change. Advise passenger of new scheduled times", `TL` the same for a waitlisted segment, `UN` is "Unable - no flight", `HX` is "Cancel confirm hold" | Travelport, support.travelport.com, "PNR Status Codes" |
| The flight that does not operate shows `UN`, and the flight on which the customer is re-accommodated shows `TK`. The booking goes to a queue of the agency. The agent must accept, modify or cancel | Travelport, "Flight disruption - NDC schedule changes" |
| "You should advise your customer of the change", and the agent then changes the advice code: `TK` to `HK`, `TL` to `HL`, `TN` to `HN`. 1 entry also removes the items with `NO`, `UC`, `UN` or `HX` | Travelport, "Work booking files in queue" |
| The acceptance "modifies either the status code of the segment or cancels unnecessary segments", with the codes by system | Travelport, "Accepting Schedule Changes" |
| An airline sends its agencies a message for each booking, and asks for an element of its own when the customer accepts | Delta, pro.delta.com, "Schedule Change and Ticket Revalidation General Overview" |

`Gateway.ScheduleStatus` puts the status on a record when a schedule
message comes: `UN` for a confirmed segment of a cancelled flight, and
`TK` for a `UN` segment of a flight that is put back. New times make a
confirmed segment `TK` with or without it. `Gateway.AdviseSchedule` marks
the flights that a passenger holds in place of a cancelled one as `TK`,
and the reaccommodation engine calls it for a record that
`irops.Engine.Advise` names as an agent's. `Gateway.AcceptSchedule` is the
acceptance: it gives each segment the status of `rescode.Accepted`, takes
off a segment that does not operate, and works the tasks of the queue.

These are not built. The airline's own message with the status of each
booking is a teletype message of AIRIMP, which is paid and was not read:
the status here comes from the schedule message. No page describes a
message to the airline when an agent accepts, and the acceptance sends
none. Delta's own element for the customer's acceptance is 1 airline's
rule. A queue has no agency of its own: a node that serves several
agencies lists the tasks of a record by the record.

## Cabins (`pkg/cabin`, `pkg/dcs`, `pkg/inventory`)

An aircraft has up to 4 cabins, and each has a 1 letter code: `F` for
first, `C` for business, `W` for premium economy and `Y` for the main
cabin. A configuration, a seat map and a load message list them from the
front: `F8C52W28Y216`.

- **The codes.** No page of IATA or of ATPCO with the codes was read:
  the standards are sold. Wikipedia's article "Fare basis code" has W as
  "full-fare" premium economy, and its article "Premium economy" says
  that "W is the most common code". Both sentences have no source there.
  ch-aviation's help page names the cabin "Premium Economy (W)".
- **The classes of a cabin.** A booking class belongs to 1 cabin, and
  the letters differ from one carrier to the next. British Airways sells
  premium economy in W, E and T, Delta in P, A and G, and United in O, A
  and R (pages of thepointsguy.com and of pro.delta.com). `cabin.Table`
  is a carrier's table of classes by cabin. `cabin.Standard` is the
  table of a carrier that files none: R, P, F and A in first, J, C, D, I
  and Z in business, W in premium economy, and each other letter in the
  main cabin. `Table.With` makes a carrier's own. An inventory takes one
  in `Inventory.Classes`, and a seat map in `CabinLayout.Classes`. How a
  carrier files its table with ATPCO was not read and is not built.
- **A cabin that the aircraft has not.** A class of such a cabin sells
  from the nearest cabin behind it, and then from the nearest in front
  (`cabin.Seats`). A passenger of first on an aircraft with business and
  the main cabin sits in business. A passenger of premium economy there
  sits in the main cabin.
- **A cabin with no seat left.** When check-in closes, a passenger who
  waits for a seat with a claim to one takes a seat of the nearest cabin
  in front that has one, and of a cabin behind only when none in front
  has one (`cabin.Others`). `Station.OtherCabins` gives a carrier
  another order: the cabins in front alone, or none. The order among the
  passengers who wait is `Station.Priority`, and then the longest wait.
  14 CFR 250.3(b) lists the factors that a carrier may use for its
  boarding priority. It names no order.
- **The record of a move.** A passenger who sits in another cabin than
  the booked one keeps the booked cabin in `UpgradedFrom` or in
  `DowngradedFrom`, with the cause in `Moved`: `paid`, `standing`,
  `oversold`, `equipment` or `agent`. `Station.UpgradeFor` moves an
  accepted passenger with a cause. A smaller aircraft that takes a
  flight seats each passenger by the same rules (`ChangeEquipment`).
  `Tally` counts, for each booked cabin, the passengers who flew in a
  cabin in front (`Up`) and behind (`Down`).
- **What is owed.** The package pays nothing. A passenger who is seated
  in a lower cabin is owed a part of the fare under Article 10 of
  Regulation (EC) No 261/2004 and under 14 CFR 250.6(c). The caller
  reads `DowngradedFrom` and pays.
- **Not built.** The final sales message does not say that a passenger
  flew in another cabin: the published list of its categories that was
  read has none for it. A booking that is upgraded before the day is a
  booking in a class of the other cabin, and no message of this package
  says that it was an upgrade. No electronic miscellaneous document is
  issued for the price of an upgrade.

## Deferred defects (`pkg/mel`)

An aircraft can fly with some items of its equipment inoperative. The
operator's minimum equipment list (MEL) says which items, for how long and
with which limits. `pkg/mel` keeps the defects that an operator deferred
under its list. `mel.Item` is 1 item of that list, and the operator supplies
it. `mel.Defer` makes a deferral and works out the time at which its repair
interval ends. `mel.Log` is the deferrals of a fleet. `Log.CanFly` says
whether an aircraft can fly a leg, and gives each reason when it cannot.
`Log.DueBy` gives the deferrals that come due by a time.

| What | The rule | Source |
| --- | --- | --- |
| The repair categories B, C and D | 3, 10 and 120 consecutive calendar days. The day on which the defect was recorded is not counted: the interval begins at the midnight that ends that day | Policy Letter 25 of the FAA's master minimum equipment list, paragraph 24: "Repair Category B. This category item must be repaired within 3 consecutive calendar-days (72 hours) excluding the day the malfunction was recorded in the aircraft maintenance record/logbook. For example, if it were recorded at 10 a.m. on January 26th, the 3-day interval would begin at midnight the 26th and end at midnight the 29th." Category C has "10 consecutive calendar-days (240 hours)" and ends "at midnight February 5th" in the same example. Category D has "120 consecutive calendar-days (2880 hours)" |
| The repair category A | The interval is the item's own: calendar days, flight days, flights or flight hours (`mel.Interval`). The day of the record is not counted for days. Flights and hours are counted from the deferral (`Deferral.Flew`) | The same paragraph: "This category item must be repaired within the time interval specified in the "Remarks or Exceptions" column of the aircraft operator's approved MEL. For time intervals specified in "calendar days" or "flight days", the day the malfunction was recorded in the aircraft maintenance record/logbook is excluded. For all other time intervals (i.e., flights, flight legs, cycles, hours, etc.), repair tracking begins at the point when the malfunction is deferred" |
| After the interval | The aircraft does not leave with the defect open: `Deferral.Over`, and `CanFly` gives the reason | ORO.MLR.105(e)(3) of Regulation (EU) No 965/2012, as the United Kingdom keeps it: the operator shall "only operate the aircraft after expiry of the rectification interval specified in the MEL when: (i) the defect has been rectified; or (ii) the rectification interval has been extended in accordance with (f)" |
| 1 extension | `Deferral.Extend` extends an interval of category B, C or D once, by the days of the category | ORO.MLR.105(f): "the operator may use a procedure for the one time extension of category B, C and D rectification intervals", and "the extension of the rectification interval is, as a maximum, of the same duration as the rectification interval specified in the MEL". The operator has the approval of its authority for the procedure and tells the authority of each extension. The guidance of the UK Civil Aviation Authority says that a list from an FAA master list has the extension for categories B and C only. The package does not know the operator's approval: the caller decides whether it calls `Extend` |
| The procedures of an item | `Item.Maintenance` and `Item.Operations` say that the item has a procedure of each kind, which a list marks (M) and (O). The package keeps the 2 marks and does not do the procedures | ORO.MLR.105(i): "the operator shall complete: (1) the operational procedures referenced in the MEL when planning for and/or operating with the listed item inoperative; and (2) the maintenance procedures referenced in the MEL prior to operating with the listed item inoperative" |
| The record | A `Deferral` names the aircraft, the item, the time at which the defect was recorded and the station | 14 CFR 121.628(a)(4): "Records identifying the inoperable instruments and equipment and the information required by paragraph (a)(3)(ii) of this section must be available to the pilot" |

The limits of an item are data that the operator gives from the remarks and
the procedures of the item (`mel.Limits`). A limit is checked against what
the caller says of a leg (`mel.Leg`). The package has 4 limits with a
number and 1 with names.

| Limit | What it is against | The example in the comments |
| --- | --- | --- |
| `MinRVR` | The runway visual range that is forecast at the destination | 550 m for an aircraft that may fly a Category I approach and no lower. Regulation (EU) No 965/2012, Annex I, as it stood on 31 January 2020, defines a Category I approach with "a runway visual range (RVR) not less than 550 m for aeroplanes" |
| `MaxDiversion` | The time of the route from an adequate airport | 60 minutes for an aircraft that may fly no extended operation. 14 CFR 121.161(a) asks for an approval for a route with a point "Farther than a flying time from an Adequate Airport (at a one-engine-inoperative cruise speed under standard conditions in still air) of 60 minutes for a two-engine airplane" |
| `MaxFlight` | The time from the take-off to the landing | The operator's own number |
| `MaxLevel` | The lowest flight level at which the leg can be flown | The operator's own number |
| `Without` | The things that the leg needs, by the operator's own names | The operator's own names |

The pages were read on 26 December 2026, through tools that give the text
of a page or a summary of it, and not its source:

- A pilot's reference page that reproduces paragraph 24 of FAA MMEL Policy
  Letter 25, revision 20 of 17 December 2012: `code7700.com/mel.htm`
- ORO.MLR.105: `legislation.gov.uk/eur/2012/965/annex/III/division/subpart+mlr`
- Annex I as it stood on 31 January 2020:
  `legislation.gov.uk/eur/2012/965/annex/I/2020-01-31`
- 14 CFR 121.628 and 121.161: `law.cornell.edu/cfr/text/14/121.628` and
  `law.cornell.edu/cfr/text/14/121.161`
- The guidance of the UK Civil Aviation Authority on MEL compliance:
  `caa.co.uk/commercial-industry/aircraft/operations/air-operator-certificates/minimum-equipment-list-compliance/`

These were not read. The FAA publishes Policy Letter 25 as a file, and its
present revision was not compared with revision 20. The pages of EASA for
CS-MMEL refused the tools, so the wording of EASA for the categories is
from the summaries of a search and is not quoted here. No page of a
regulator says whether the calendar days are days of UTC or of a local
time: `Defer` counts them in the zone of the time that the caller gives. No
master list of an aircraft type was read, because each is a file: the
package has no item of its own, and the items in its tests are made up.

These are not built. The package does not do the maintenance procedure or
the operational procedure of an item, and it does not print a placard. It
does not know which 2 items may not be inoperative together. It has no
configuration deviation list and no list of equipment that is not
essential. A `Log` keeps its deferrals in memory: `Log.Deferrals` and
`Log.Load` are for an operator that keeps them in a store of its own.

## Dispatch (`pkg/dispatch`, `pkg/ats`)

`dispatch.Build` works out the fuel plan of a flight from a `Request`. The
plan has each part of the fuel by name and the total. With weights it has
the zero fuel, take-off and landing weights against their limits. With a
forecast it says whether the rules require a destination alternate. The
package has no aircraft data. The caller gives the burn in the cruise and
in a hold for 1 hour, the burn of the taxi for 1 minute, the speed, and the
weights. A leg gives its minutes, or its distance in nautical miles with
the wind along the track. A leg can also give its fuel, which the plan
then uses as it is.

A `Rules` value is the rules of 1 regime. 4 are shipped.

| Rules | What it is | Read on |
| --- | --- | --- |
| `Domestic` | 14 CFR 121.639: the fuel to the airport of dispatch, then to the most distant alternate where one is required, then for 45 minutes at normal cruising fuel consumption | law.cornell.edu/cfr/text/14/121.639 |
| `Flag` | 14 CFR 121.645(b): the fuel to the airport of release, then for 10 per cent of the time of that flight, then to the most distant alternate if one is required, then for 30 minutes at holding speed at 1,500 feet. Paragraph (c): 2 hours at normal cruising fuel consumption for a destination with no available alternate | law.cornell.edu/cfr/text/14/121.645 |
| `FlagPropeller` | 14 CFR 121.641: after the alternate, 30 minutes and 15 per cent of the time to the 2 airports, or 90 minutes when that is less. Paragraph (b): 3 hours with no available alternate | law.cornell.edu/cfr/text/14/121.641 |
| `EASA` | Point CAT.OP.MPA.181(c) of Regulation (EU) No 965/2012 and AMC1 to it: taxi, trip, contingency (5 per cent of the trip fuel, or 5 minutes at holding speed when that is more), destination alternate (15 minutes at holding speed with no alternate), final reserve (30 minutes at holding speed for a turbine engine), additional, extra and discretionary fuel | The copy of the regulation in the regulatory library of the Civil Aviation Authority of the United Kingdom, regulatorylibrary.caa.co.uk/965-2012/ |

The alternate rule of each is a function of the `Rules` value.

| Rules | No alternate is required when | Read on |
| --- | --- | --- |
| `Domestic` | 14 CFR 121.619(a): for 1 hour before and after the estimated time of arrival, the ceiling is at least 2,000 feet and the visibility at least 3 miles | law.cornell.edu/cfr/text/14/121.619 |
| `Flag`, `FlagPropeller` | 14 CFR 121.621(a)(1): the flight is not more than 6 hours, the ceiling is at least 1,500 feet above the lowest circling MDA where a circling approach is required and authorized, or else at least 1,500 feet above the lowest published minimum or 2,000 feet, whichever is greater, and the visibility is at least 3 miles, or 2 miles more than the lowest applicable minimum | law.cornell.edu/cfr/text/14/121.621 |
| `EASA` | Point CAT.OP.MPA.180(b): the flight is not more than 6 hours, 2 separate runways are usable, and the ceiling is at least 2,000 feet or the circling height and 500 feet, with a visibility of at least 5 km. An isolated aerodrome has no alternate | The same library, on its page of the regulation as it stood before 30 October 2025 |

These parts are not built. 14 CFR 121.619 asks for a second alternate when
the weather at the destination and at the first alternate is marginal, and
does not say what marginal is. 14 CFR 121.645 gives no burn for the 10 per
cent of the time: the package uses the cruise burn. The variations of the
European scheme are not built: a contingency of 3 per cent with an
en-route alternate, a statistical contingency, and the fuel of an isolated
aerodrome. The regulation at eur-lex.europa.eu and EASA's own page of its
rules gave no text to the tool that read them, so the European points were
read on the copy of the United Kingdom, which keeps the numbering.

The cost of weight is a figure of the caller. With `Performance.Carry` a
flight burns more for each kilogram that it lands with over
`Performance.Weight`, for each hour of the trip. The package gives no
number for it.

`pkg/ats` carries what a plan gives the flight plan. Field 16 has the
alternates after the destination and the elapsed time. Item 19 is
`Message.Supplementary`: the total fuel endurance is `E/` and 4 figures,
and the persons on board are `P/`. `TypeSPL` is the supplementary flight
plan. The forms are from EUROCONTROL's IFPS Users Manual, items 77, 105 and
106, which is public. The manual says that item 19 is filed after the
elements of item 18, that the plan which goes on to the units does not
carry it, and that it goes out as an SPL when a unit asks. It shows the
elements of item 19 after those of item 18 and does not show what divides
the 2 in a filed plan. ICAO Doc 4444 has the form, and it is sold. The
package writes item 19 as a field of its own, with a hyphen, and reads
both forms. The manual was read in a text copy of it, and not on a web
page.

## Recovery of a disrupted day (`pkg/recovery`)

`recovery.Solve` takes the state of 1 carrier's day as a `Problem` and
gives a `Plan` for the rest of it. The problem has the flights that have
not landed, the aircraft, the crews, the passengers as parties with their
whole trips, what each airport cannot take, and the costs. The plan has
the time, the aircraft and the crew of each flight, the flights that do
not fly, the moves, the parties whose trips change, and the cost of the
day line by line. The package has no data of an airline: each time, seat,
limit and cost is an input. It uses the standard library and `pkg/crew`.

The moves are those of an operations desk: a flight that waits, a
cancelled flight, 2 aircraft that take each other's flights (also of 2
types, when the caller says the type may stand in), a ferry, a spare
aircraft, a flight that another crew takes, a reserve crew, a crew that
rides a flight to another airport, and each party on the flights that are
left. A move has its cost in the plan, the amount by which the day's cost
fell with the step that has it, what that step changed in words, and the
passengers of its flight with those of them who connect.

### The method

- **What it optimises.** The sum of the lines of `Bill`: the delay of the
  flights, the cancelled flights, the passengers by the minutes and the
  hours that their trips end late, the missed connections, the passengers
  who are moved, those with no seat today and their fares, the ferries,
  the spares, the swaps, the reserves, the positioned crews, and the
  aircraft and the crews that end the day out of place.
- **The simulation.** A plan is a set of decisions. The simulation flies
  the flights in the order of their times. A flight leaves when its
  aircraft and its crew are at its airport, when the airports take it and
  when the crew may fly it. A flight whose aircraft or crew is at another
  airport does not fly. A party that loses a flight, misses a connection
  or has no seat in a smaller cabin goes on the earliest 1 or 2 flights
  with seats, the highest fare by passenger first.
- **The descent.** For each flight in trouble the search builds the moves
  of a desk, has the cost of the day after each from the simulation, and
  makes the move that lowers the cost most.
- **The look-ahead.** The search makes each move that does not lower the
  cost alone, descends among the flights that the move touched, and keeps
  the 2 together when the day then costs less.
- **A limit of time** stops the search, and the plan is the best that was
  found. The search draws no random number.

The search is not a method of the papers below. It has their moves and
their costs, and it needs no solver of linear programs.

### What it does not consider

- A party is not divided, and it is carried on from the airport where its
  trip broke, on 1 or 2 flights of the carrier. No other carrier's flight
  is in the problem.
- An aircraft and a crew fly their flights in the order of the flights'
  times. A flight that the plan holds flies at the place of its new time.
  The plan says that minute (`FlightPlan.Held`), and a problem can begin
  with the hold that the day has already (`Flight.Held`).
- A ferry has pilots of its own, in its cost. An aircraft of the problem
  says from which minute those pilots are with it where it stands, or
  that none can come (`Aircraft.FerryFrom`), and the flight of the
  problem that they ride to it (`Aircraft.FerryRide`). The plan has no
  ferry of an aircraft to which no pilots come, and a ferry leaves no
  earlier than its pilots are there: for pilots who ride, after that
  flight lands in the plan. After an aircraft has flown a flight of the
  problem, the solver has pilots for a ferry of it at each airport. A
  crew that rides a flight takes no seat.
- A rate of an airport gives its places in the order of the flights'
  times.
- The times have no uncertainty. The day after is in the plan as the cost
  of an aircraft or a crew that ends the day out of place.
- A passenger whose next flight is cancelled does not miss a connection.
  With a low cost of a cancelled flight, a plan cancels that flight and
  does not pay for the missed connections.

### How far from the best plan

The search proves nothing about its plan. 3 measures are in the tests.

**Every plan of small days** (`TestTheSearchAgainstEveryPlanOfSmallDays`).
A day has 3 airports, 4 or 5 flights, 2 or 3 aircraft, parties that
connect, and 2 things that break it. The test tries every plan of the day:
each flight cancelled, or with each aircraft, each crew, its own time or 1
or 2 hours later, and a ferry or none. `RECOVERY_DAYS=100` gave these
figures on 26 December 2026.

| The days | Plans tried | A move lowers the cost | The search has the best plan | Over the best plan, as a mean | At the most | The descent alone has it |
| --- | --- | --- | --- | --- | --- | --- |
| 100 days of 3 aircraft | 5,500,000 | 50 days | 93 days | 0.72% | 34.4% | 82 days |
| 100 days with ferries | 6,311,981 | 64 days | 95 days | 0.97% | 46.9% | 82 days |
| 100 days with crews | 13,032,100 | 42 days | 88 days | 2.83% | 106.3% | 78 days |

On 24 of the 300 days the search does not have the best plan, and on 1
day its plan costs 2 times the best. The days with crews are the weakest.
The test of the package tries 12 days of each kind and holds the counts
of those days.

**A bound.** `Plan.Bound` is the cost that the airports and the slots
force with every aircraft and every crew where it is needed. No plan
costs less. It has no aircraft, no crew and no seat in it, so the
distance from a plan to it is large on a day that has few aircraft.

**A published example** (`published_test.go`). P. He, "Time-band network
model and binary tree algorithm for multimodal irregular flight recovery",
Scientific Reports 14, 5242 (2024), has 3 aircraft and 12 flights, with
each time and each cost on its page. With 1 aircraft out of the day the
page's plan costs 99,430 dollars. The simulation gives the page's plan
that cost. The search has a plan of 75,700 dollars that the page does not
have: the third aircraft flies 1 of the flights, and 1 flight is
cancelled in place of 2. With no end of the day a plan of 38,000 dollars
exists, which was worked by hand, and the search does not find it: it
needs 5 flights held one after the other, and each hold alone makes the
day worse. With an airport closed for 3 hours the page's plan costs 7,400
dollars and is the day with no move. The search has a plan of 6,600
dollars with a change of aircraft. The page says its model has a curfew
and gives no hour of it.

### The time

`TestTheTimeByTheSizeOfTheCarrier` solves a day of a carrier with hubs:
each aircraft flies 3 or 4 round trips, 1 hub is closed for 3 hours, 1
aircraft in 20 comes late, and 1 passenger in 4 connects. The figures are
of 1 January 2027 on a laptop with 4 threads for the process, while
other work had the machine at a load of 40 or more.

| Flights | Aircraft | Crews | Parties | The day with no move | The descent alone | A limit of 10 s | A limit of 60 s | The bound |
| --- | --- | --- | --- | --- | --- | --- | --- | --- |
| 300 | 43 | 87 | 5,322 | 3,006,768 | 2,064,840 in 0.7 s | 2,013,722 | 2,013,722, and the search ends by itself in 18.1 s | 244,650 |
| 2,000 | 285 | 571 | 35,580 | 17,656,130 | 11,163,780 in 11.2 s | 11,158,726 | 10,632,362 | 1,173,900 |
| 5,000 | 722 | 1,450 | 89,060 | 39,156,436 | 23,903,958 in 27.6 s | 24,036,598 | 23,391,236 | 2,377,700 |

The costs are in the unit of the test's own day. With 5,000 flights a
limit of 10 seconds stops the descent before its end, and the plan is
0.6% above the plan of the whole descent. The 50 seconds more of a limit
of 60 seconds lower the cost by 2.7%. The distance to the bound is large
on each day: the bound has no aircraft in it, and 1 aircraft in 20 comes
late.

A desk gives the solver a limit. The descent is the plan of a few seconds,
and the look-ahead uses the rest of the limit.

### What was read

Each page was read through a tool that gives an extract of the page. No
file was downloaded.

| What | Read on | What was taken |
| --- | --- | --- |
| The ROADEF Challenge 2009, "Disruption management for commercial aviation", subject of Amadeus: aircraft and passengers are re-assigned together, and the order aircraft, crew, passengers is called flawed | roadef.org/challenge/2009/en/sujet.php | The 3 resources in 1 plan |
| Its rules: only a departure is delayed and the time in the air is fixed, an airport has a capacity for each window of 1 hour, a passenger needs 30 minutes to connect, the delay of a passenger is measured at arrival | roadef.org/challenge/2009/en/faq.php | Fixed block times, the rate of an hour, the passenger's delay at the end of the trip |
| Its limit of 10 minutes for a solver, and its final scores | roadef.org/challenge/2009/en/reponse.php and resultats.php | The limit of time as an input |
| A review of airline disruption management: the winning method of the challenge has the phases construction, repair and improvement, and the crew recovery of Lettovsky, Johnson and Nemhauser works a window of 8 hours and 121 crews | engineering.org.cn/engi/EN/10.1016/j.eng.2020.08.021 | A search that keeps a plan that can be flown at each step. The page has a note of a retraction in its history, which was not checked |
| Arguello, Bard and Yu 1997, a greedy randomised search for aircraft routing: its moves are the cancelled circuit, the route that takes flights of another, and the exchange of the ends of 2 routes | patents.google.com/patent/US6314361 and ideas.repec.org/a/spr/jcomop/v1y1997i3d10.1023_a1009772208981.html | The round trip that is cancelled or given, and the 2 aircraft that take each other's later flights |
| Thengvall, Bard and Yu 2000: a plan near the original routings | search.isc.ac/inventory/10/7697.htm | The cost of a swap |
| Bratu and Barnhart 2006: the delay and the disruption of the passengers in the objective | iaorifors.com/paper/58034 | The parties with their trips in the cost |
| Jarrah and others 1993: 2 network models, for delays and for cancellations | ideas.repec.org/a/inm/ortrsc/v27y1993i3p266-280.html | Nothing: a network flow needs a solver, and delays and cancellations are in 1 plan here |
| Recent studies: 440 to 800 flights in 20 to 30 minutes with exact methods, and a plan "within at most a few minutes" for a control centre | arxiv.org/html/2505.04274v1 and the review above | The sizes and the times to hold the solver against |
| P. He 2024, the example of 3 aircraft | pmc.ncbi.nlm.nih.gov/articles/PMC10912574/ | The 2 cases of the tests |

The subject of the challenge with its weights, and the papers of the
finalists, are files that were not opened. The costs of a delay and of a
cancelled flight of the EUROCONTROL standard inputs
(ansperformance.eu/economics/cba/standard-inputs) were read and are not
in the package, which has no cost of its own.

### What is not built

- A proof of the best plan, or a bound that has the aircraft in it.
- Flights of other carriers for the passengers, and a party that is
  divided between 2 flights.
- A new flight that the plan creates, a change of a flight's route, and a
  flight that is flown faster.
- The cumulative limits of a crew over days. `recovery.Rules` checks 1
  duty against the tables of `pkg/crew`.
- Maintenance as work that the plan moves. An aircraft has a station
  where it must end the day and a minute after which it does not fly.
- Days after the first. The plan is of 1 day.

## UN/EDIFACT (`pkg/edifact`)

`pkg/edifact` implements ISO 9735 syntax. This layer is exact. It is the most
heavily tested part of the codebase.

The package implements:

- `UNA` service string advice, including non-default separators. The decoder
  validates that each service character is plausible. A plausible character is
  printable ASCII, not alphanumeric and not whitespace. A corrupted header
  therefore fails cleanly instead of splitting the whole interchange wrongly.
- Release characters, including `??` for a literal, with a diagnostic when a
  release precedes a non-service byte.
- Repetition separators, active from syntax version 4. The decoder re-reads an
  interchange that declares version 4 with no `UNA` with version 4 rules. It
  does this only when `UNB` `S001` is coherent and the re-read reproduces the
  version that caused it. Otherwise, decoding would not be a fixed point.
- Empty elements and components preserved by position. The encoder truncates
  trailing empties, as the standard requires.
- Envelope validation. The decoder matches `UNB`/`UNZ` control references and
  counts, `UNG`/`UNE` functional groups, and `UNH`/`UNT` references and
  segment counts. These checks catch a truncated or spliced interchange, which
  is what a store-and-forward link produces.
- Character repertoires `UNOA` and `UNOB` exactly. `UNOC` through `UNOK` are
  approximated as printable 8-bit. `UNOY` is UTF-8.
- `Interchange.Finalize()`, which recomputes `UNT` and `UNZ` counts from the
  current contents. Miscounted trailers are the most common EDIFACT
  integration defect, and avoiding them is mechanical.

`FuzzRoundTrip` asserts that anything decodable re-encodes and re-decodes to
the same bytes. It has found 6 defects so far. The first 2 were a
whitespace-only segment tag and a released line break. The next 2 were a
6-character tag that collided with `UNA` and an out-of-range syntax version
that drove a rescan. The last 2 were a `UNA`-implied repetition setting
dropped on re-encode and an explicit `UNA` dropped when the syntax matched the
defaults.

Every defect had the same cause. Decoding depended on its own output. None of
them would have been found by hand. Run the fuzzer in CI.

## PADIS (`pkg/padis`)

PADIS is the IATA message mapping over EDIFACT.

The shipped profile has these segments:

| Segment | Carries |
| --- | --- |
| `MSG` | Message function |
| `ORG` | Originator: system, office, agent |
| `TIF` | Traveller names |
| `TVL` | Travel product: dates, board and off points, carrier, flight, class |
| `RPI` | Seat count and status for the preceding `TVL` |
| `SSR` | Special service requests |
| `RCI` | Reservation control information: the locators each party holds |
| `IFT` | Free text: contacts, remarks, other service information |

The package builds and applies `PAOREQ` and `PAORES`. It builds `PNRGOV` and
`PAXLST` for the pushes to a state and applies them when they arrive.
`TKCREQ` and `TKCRES` carry ticket control (`pkg/gateway/ticket.go`).
`DCQCKI` and `DCRCKI` carry through check-in (`pkg/iatci`,
`pkg/gateway/through.go`). Each of these maps onto a record.

`Profile.Handlers` is a map from segment tag to handler. Override a handler
for a link whose composition differs. A segment that no handler claims becomes
an unparsed fragment on the record. It does not become an error.

**The segment shapes are verified against the published guide.** IATA
publishes the PNRGOV EDIFACT Implementation Guide openly, and it documents the
same PADIS segment composition that these messages use. Checking the segment
shapes above against it corrected 4 things. The traveller type in `TIF` was
read as a title. `TVL` element 3 is a marketing/operating carrier pair rather
than one code. `ARNK` and `OPEN` segments, where the date and city pair are
conditional, were discarded as unparsed fragments.

Carrier-specific deviations still exist, and a partner's own implementation
guide remains authoritative for their link.

## Availability (`pkg/avail`, `pkg/avs`)

`pkg/avail` is the store, and it is independent of any message format. AVS
pushes status over teletype, NDC returns it inside an offer, and direct access
answers per shop. All 3 sources land in the same cache. A consumer of
availability does not distinguish between the sources.

The decision depends on 2 fields. **Age** matters because a status is a claim
about a moment, and a stale claim is not evidence. Past the trust window, a
lookup reports Unknown, and the booking sends a request to the carrier
instead. **Source** matters because a broadcast, a direct answer and an
operator override are not equally authoritative. A weaker source must not
overwrite a fresher, stronger source.

These fields drive this decision:

| Belief | Action | Wire |
| --- | --- | --- |
| Open | sell now, tell the carrier after | `SS` |
| Open, fewer seats than wanted | ask | `NN` |
| Closed | refuse before sending anything | — |
| Waitlist | ask for the waitlist | `LL` |
| Unknown or stale | ask | `NN` |

Unknown is not Closed, by design. Closed is the carrier's answer. Unknown is
our lack of information. Conflating them either blocks sellable inventory or
sells inventory that nobody offered.

`pkg/avs` decodes the messages. The normative source is AIRIMP Chapter 4,
which is paid. Its published contents page names the shape. The shape is
status code families C, AS, L and LA, then numeric availability as Options 1,
2 and 3, **each marked bilateral**. The 3 numbered options are explicitly
bilateral. This is the standard stating that the numeric form is agreed per
partner.

The grammar is therefore a profile, and the code meanings are configuration.
The standard describes this arrangement. It is not a way around the paywall.

The default status map holds only `O`, `C`, `L` and `R`. The meaning of these
codes is not in doubt. `AS`, `LA` and the numeric families are absent by
design. An unmapped code produces an error diagnostic that names it. A guess
would grant free sale on a class that the carrier may have closed. Configure
these codes per link from the partner's agreement.

## Status codes (`pkg/rescode`)

`pkg/rescode` holds the vocabulary that both formats share.

| Category | Codes |
| --- | --- |
| Request | `NN` `LL` `SS` `DS` `GN` `PE` `RQ` |
| Reply | `KK` `KL` `UC` `UN` `US` `UU` `NO` `TK` `TL` `TN` |
| Holding | `HK` `HL` `HN` `RR` `PN` |
| Cancel | `XX` `XK` `HX` |
| Advice | `SC` `WK` `WL` `WN` `IX` `DL` `MM` |

`ReplyTo` maps a reply to the holding that a requester should record:
`KK`→`HK`, `US`→`HL`, `UC`→ nothing held. Private bilateral codes parse and
report an unknown category. They do not fail. `Accepted` is what an agent's
acceptance of a schedule change does to a segment: `TK`→`HK`, `TL`→`HL`,
`TN`→`HN`, and a segment with `UN`, `UC`, `NO`, `HX`, `WK`, `WL` or `WN`
comes off the record.

## Transport (`pkg/transport`)

`LengthPrefix` covers most carrier links. Header width, byte order, and
whether the count includes the header are configuration. They are not code.
`Sentinel` frames on a terminating byte sequence. Type B arrives this way on
links that carry the classic end-of-message.

## MATIP (`pkg/matip`)

`pkg/matip` implements RFC 2351 from the RFC itself. The RFC is an open IETF
document. This layer can therefore be exact.

The header is 4 bytes. It holds 5 zero bits, a 3-bit version that must be
001, a control flag, and a 7-bit command. The last field is a 16-bit length
**that covers the whole packet, including the header**. The length rule
bounds a Type B message carried in one packet to 65,531 bytes.

Type B uses 3 control commands and a data packet. The control commands are
session open, open confirm and session close. The payload of the data packet
is the Type B message. The handshake settles character coding, the
responsibility-transfer protocol, and optionally the host identifiers. Either
side can initiate. A collision is broken in favour of the higher IP address.

The package implements the full Type B packet and session layer, on IANA port
351. It does not implement Type A, which is interactive terminal traffic on
port 350. It does not implement BATAP acknowledgement semantics above MATIP
either.

The RFC has one inconsistency. It places the host identifiers at "bytes 9,10
and 11,12". That position cannot be reconciled with the 10-byte packet length
that the RFC states 2 paragraphs earlier. The bit diagram and the stated
lengths agree with each other. This implementation therefore follows them and
puts the identifiers at offsets 6..9. Confirm the position against a partner's
interface control document.
