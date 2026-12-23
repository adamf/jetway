# Working on Jetway

An open-source messaging gateway for airline and GDS reservation traffic. Go,
MIT, `github.com/adamf/jetway`.

## The rule that matters most: say what you actually know

Most of the formats here are defined in paid IATA publications that were not
bought. That is not a reason to guess quietly — it is a reason to be explicit
about which layer is which.

| Layer | Standing |
| --- | --- |
| `pkg/edifact` (ISO 9735), `pkg/edifact` CONTRL, `pkg/matip` (RFC 2351) | **Specified.** The documents are public. Conformance can be checked and is. |
| `pkg/typeb` limits, PDM | **Specified.** IATA's Type B whitepaper is free. |
| `pkg/padis` | **Partly.** The PNRGOV implementation guide is free and checking against it fixed four real bugs; the PNRGOV push itself is **specified**, tested against the guide's worked example verbatim. PAOREQ/PAORES remain inferred. |
| `pkg/airimp`, `pkg/avs`, `pkg/ssim` | **Inferred.** Profiles, not conformance. AIRIMP and SSIM are paywalled. The chapter 7 file layout in `pkg/ssim/file.go` is the one two independent open-source parsers implement identically and is tested against one's sample records; still a reproduction, not the manual. |
| `pkg/ndc` | **Specified.** Schemas and real carrier examples are public. |
| `pkg/mvt` | **Inferred, closely.** AHM 780/781 is paid, but OAG publishes the element tables and verbatim examples this package is built and tested against. |
| `pkg/dcs` PSM, PTM, LDM, CPM | **Inferred, closely.** RP 1715/1718 and AHM 583/587 are paid, but airports and handlers reproduce the practices' own worked examples; the parsers are tested against those verbatim. |
| `pkg/dcs` PFS, ETL | **Inferred.** No free reproduction of RP 1719/1719c was found. The layouts follow the PNL family; the category vocabulary is public. |
| `pkg/ancillary` | **Structure from public rules, contents the caller's.** 14 CFR 260.2 defines an ancillary service. The reason for issuance codes are those of IATA's free EMD guide (`pkg/pnr`). The rules are read by first match in sequence, which is how a filed optional service record is read. The industry sub codes are filed with ATPCO and were not free to read, so the package carries none. |
| `pkg/dcs` oversale | **Practice, not a document.** A booked passenger at a full cabin waits for a seat, volunteers are asked for, and the rest are denied boarding: the order follows 14 CFR 250.2b and the practice the Government Accountability Office describes (GAO-20-191). No standard sets the procedure inside a departure control system. The PFS reports an involuntary denied boarding under `INVOL` and a volunteer under `OFFLD`, which is this project's reading of the category vocabulary. |
| `pkg/atfm` | **Specified.** EUROCONTROL's ATFCM Users Manual is public; the slot messages follow its ADEXP field vocabulary and are tested against its Annex B examples verbatim, the regulation causes against its Annex D. The Network Manager's B2B services are not reproduced. |
| `pkg/crew` | **Specified.** 14 CFR Part 117 is public law; Tables A and B, §117.19, the cumulative limits of §117.23 and the rest of §117.25 are transcribed from the eCFR text and tested value by value; flight attendant rules are §121.467(b) and §121.391(a), likewise. Other regimes are a Rules value the caller supplies. The pay arithmetic (`PayRules`) is **shape specified, numbers the caller's**: credit as the greater of scheduled or actual block, a minimum per duty, a 1:3.5 trip rig and a 1:2 duty rig is section 11.D of APFA's public On-Duty Contract Guide (2016), and a test uses its numbers. |
| `pkg/baggage` tracing | **Inferred.** WorldTracer's AHL, OHD and FWD files are the vendor's formats and are not published; the element codes and layout here are the ones handler training material reproduces, kept as an extensible profile with unknown elements verbatim. |
| `pkg/aftn` | **Specified.** ICAO Annex 10 Volume II is public; the envelope is tested against the Annex's own example. |
| `pkg/ats` | **Specified via free reproductions.** Doc 4444 is sold, but the FAA's ICAO flight planning guidance reproduces the message forms with verbatim examples the parser is tested against. |
| `pkg/acars` | **Inferred, closely.** ARINC 620 is sold; OAG publishes the element table and verbatim OOOI examples this package is built and tested against. |
| `pkg/dcs` load control | **Method specified, data representative.** The AHM 560/565 index arithmetic is the published method; `DefaultFleet` is rounded type-class data, not any operator's. |
| `pkg/fare` | **Model specified, record layouts not reproduced.** Fare components, priceable units (one way, round trip, open jaw, circle trip) and the scope each rule is measured over follow Carl de Marcken's public "Computational Complexity of Air Travel Planning" (ITA Software, 2003), and the tests price that paper's worked examples verbatim. The rule categories are ATPCO's by number and meaning, which are public; the record layouts are licensed and not reproduced. The mileage system, the IATA construction checks, stopovers for a charge and the back-to-back restriction are not implemented. The package carries no fare. Callers supply a tariff. |
| `pkg/paxlst` | **Specified.** The WCO/IATA/ICAO PAXLST implementation guide is public; the package follows its segment tables and is tested against its worked examples verbatim. SSR DOCS layout is inferred from published entry formats. |
| `pkg/iatci` | **Inferred, closely.** DCQCKI/DCRCKA and their segments follow the PADIS release 01.1 structures as mirrored publicly by EDI schema vendors, element by element; the IATCI Implementation Guide (members only) was not consulted, so usage is this package's profile. |
| `pkg/inventory` | **Method specified.** Serial nested class authorisations are the textbook leg-based inventory control, EMSR-b (Belobaba; Talluri and van Ryzin ch. 2) sets them from a forecast, and leg bid prices -- additive from those ladders, or the duals of the deterministic network programme (Talluri and van Ryzin ch. 3) solved by a plain simplex -- give the network control over connecting itineraries; the numbers are the caller's. The EMSR-b tests check against the normal table, not the code. `Controller.Value` nests a request by its value net of the channel's cost, which is practice and not a document. `History` is the forecaster: a flight's record by time frame and lowest class on sale, unconstrained by the time on sale (the maximum-likelihood rate of a Poisson stream observed part of the time), then the marginal revenue transformation of Fiig, Isler, Hopperstad and Belobaba (2010). Its tests check against tables 1 and 2 of that paper and against example 5 of Cooper, Homem-de-Mello and Kleywegt's spiral-down paper. How long a strategy is believed (`trusted`) is an estimate. `Complete` reads a time frame with nothing exposed as a frame with no demand, which is this package's reading of a log counted in shoppers. `NetworkValue`, `VirtualClass` and `Protection` are displacement-adjusted virtual nesting as Belobaba's lecture on origin-destination control gives it (MIT OpenCourseWare 16.75J, lecture 20, 2006), and the tests check against that lecture's virtual class mapping and its bid price example. `DualPrices` is **this package's own method** for the same deterministic programme: a descent on its dual, held by its tests to within 1 part in 2,000 of the simplex. Overbooking (`Shows`, `Deterministic`, `Probabilistic`, `CostBased`) is the terms and the 3 models of Peter Belobaba's lecture "Flight Overbooking: Models and Practice" (MIT OpenCourseWare 16.75J, lecture 19, 2006). The tests check against the lecture's worked figures and, for the cost-based model, against its 2 charts read by eye. |
| `pkg/bsp` | **Specified.** IATA publishes the BSP Data Interchange Specifications Handbook (DISH 23) free; the HOT records follow its chapter 6 layouts column by column, amounts are signed by its over-punch table and add up by its section 6.7, all tested against the handbook's own figures. ADM and ACM memos carry the related document in BKS45 as chapter 6 lays it out. Net reporting, card data and tax on commission are left to bilateral schemes and not implemented. |
| `pkg/ops` | **Practice, not a document.** Deriving the MVT from the aircraft's OOOI report, opening the flight from the carrier's own PNL, and filing the slot against the callsign are what every operations system does; there is no standard for the desk itself, only for each message it handles, and those are the codec packages' standings. |
| `pkg/irops` | **Practice, not a document.** Moving a cancelled flight's passengers to another flight, over a routing of several legs for the rest of the trip, and the airline's own side of it (`Reaccommodate`) are what a reaccommodation desk and a reservation system do; no standard sets the procedure. The status codes are AIRIMP's as `pkg/rescode` has them. IATA Resolution 735d, on an involuntary change of carrier or routing, is in the paid Resolutions Manual and was not read. The order of the passengers, the order of the routings and what counts as a connection are seams, each with a default that is named as a default. |
| `pkg/prorate` | **Method public, provisos not.** Straight rate proration by mileage is the arithmetic every prorate manual starts from; the Prorate Manual's prorate factors and filed provisos are sold and not reproduced. `Divide` applies the forms a special prorate or codeshare agreement commonly takes (a fixed amount, a share of the fare or of the local fare, a floor, a ceiling, a service charge or commission); every term and rate is the caller's. |
| `pkg/mct` | **Specified.** IATA publishes SSIM chapter 8 (issue of March 2021) and the MCT guides free. The 200-byte records follow section 8.9.3 byte for byte, the hierarchy is the table of section 8.6 with the tie rules of 8.10.3, and the tests use the chapter's sample records and its Miami, New York and connection-filter examples. A fuzzed round trip found that an invalid status was written and then refused. No station's times are carried: the file is the aggregators'. |

When you implement something in the inferred category, say so in the package
doc, make it an extensible `Profile`, and keep unrecognised input verbatim.
Never write a doc comment that implies conformance you cannot demonstrate.

`docs/roadmap.md` has a section naming each paid document and what its absence
costs. Add to it rather than scattering another caveat: the point of collecting
them is that they are one procurement decision, not six unrelated apologies.
The **AIRIMP divide message** is the most expensive single absence — it is why a
split booking cannot be advised to its carriers.

When public sources **disagree** about a rule — as they do for the ticket check
digit — implement one, make it advisory rather than a gate, and document the
disagreement. Rejecting valid input on an uncertain rule is worse than
accepting invalid input.

## Search for a free source before writing "blocked"

Every single time this has been done, it paid:

- The free **PNRGOV guide** corrected four `pkg/padis` bugs whose tests passed
  because the tests encoded the same guess as the code — and later unblocked
  half the divide feature, because `EQN` and `RCI` describe how PADIS
  represents a split.
- The free **EMD guide** corrected three errors in a guessed coupon status list
  and supplied the open/interim/final structure the guess had missed.
- The free **CONTRL UNSM** made that whole layer checkable rather than inferred.
- The free **Type B whitepaper** produced the 4 KB cap and PDM, neither
  implemented.

Look for: the free table of contents (it names messages and sections, which
narrows what is genuinely unknown), government and regulator implementation
guides, vendor and airport-authority reproductions, and adjacent free standards
sharing a vocabulary. Then state precisely what remains unknown. "We do not
have the manual" was doing too much work until it was replaced by a table.

## Invariants — do not break these

- **Capture precedes interpretation.** Raw bytes are durable before anything
  parses them. This is what makes replay-after-parser-fix possible.
- **Never regenerate raw bytes from a parse.** `Message.Raw` is the evidence. A
  re-encode is a different artefact. `typeb.MarkPossibleDuplicate` edits bytes
  textually for exactly this reason.
- **Nothing undecodable is discarded.** Unknown lines become fragments;
  undecodable messages go to the DLQ with bytes intact.
- **PNR state is an event-sourced projection** with optimistic concurrency. A
  write carries the version it read; on `ErrConflict`, re-read and reapply.
- **Wire syntax is exact; message grammar is a profile.**
- **No personal or payment data in the message log.** There is no encryption at
  rest. `pkg/ndc` refuses payloads carrying card numbers *before* capture.

## Testing discipline

**The trap this repo has fallen into twice:** tests that encode the same guess
as the implementation prove nothing. Four PADIS bugs and seven EDIFACT bugs
both passed their own tests. Guard against it by:

- Checking against an **external** artefact where one exists — a published
  spec, a real captured message, another implementation's corpus.
- **Fuzzing round trips.** `pkg/edifact` and `pkg/typeb` both have
  `FuzzRoundTrip`, and each found real defects of the same shape: *a decoder
  depending on its own output*. Add one for any new codec.
- Writing fixtures **by hand** from the spec, not by calling your own builder.
  A hand-built UNB fixture caught an off-by-one in element position that a
  round trip would have missed.

**The scenario suite is the other half.** `go test ./internal/scenario` drives
end-to-end exchanges through the real assembly from `pkg/node` -- the same
one `jetwayd` builds -- with the demo carriers on real TCP. `cmd/jetwayload`
runs the identical scenarios concurrently and reports latency. Add a scenario
for anything that crosses a link; unit tests do not catch what only shows up
with a partner on the other end. Writing it found four real defects, including
a booking whose lowercase agent name made every EDIFACT request unencodable.

A new test does not count until it has been **watched to fail** against the old
behaviour. Every regression test added for the lookup, sweep and scenario work
was checked that way, and it is cheap: revert the fix, run the test, restore.

Store changes must pass the conformance suite against **both** backends:

```sh
# throwaway postgres; the socket path must be short or it will not start
initdb -D /tmp/jwpg -U postgres --auth=trust
pg_ctl -D /tmp/jwpg -o "-p 55432 -k /tmp -c listen_addresses=127.0.0.1" -l /tmp/jwpg/log start
createdb -h 127.0.0.1 -p 55432 -U postgres jetway_test
JETWAY_TEST_DSN="postgres://postgres@127.0.0.1:55432/jetway_test?sslmode=disable" go test ./...
```

Without `JETWAY_TEST_DSN` the Postgres backend is skipped silently, and the
in-memory store has drifted from it before.

## Running it

```sh
go run ./cmd/jetwayd        # gateway + three simulated carriers, console on :8080
go run ./cmd/jetwayctl decode captured.tty
```

The demo carriers dial loopback **inside the process**, which is why a container
host runs this unchanged and a function platform cannot.

## Layering

Everything importable lives under `pkg/`, in two layers. The codec packages
(`typeb`, `edifact`, `airimp`, `padis`, `avs`, `ssim`, `ndc`, `matip`, `pnr`,
`rescode`, `avail`, `pnl`, `baggage`, `mvt`, `dcs`, `aftn`, `ats`, `atfm`, `acars`, `bsp`, `prorate`, `crew`, `mct`, `fare`, `ancillary`) must not import the application packages (`gateway`,
`store`, `node`, `queue`, `ingress`, `egress`, `transport`, `config`, `demo`,
`api`, `metrics`, `telemetry`, `spool`, `ulid`, `ops`). The application packages were
promoted out of `internal/` on 2026-08-31 so external consumers -- the world
simulator first among them -- can embed a node; treat their exported surface as
API now, not as private plumbing. Only `internal/scenario` (the test harness)
stays internal.

## Conventions

- Comments explain **why**, not what. If a line needs a comment saying what it
  does, rewrite the line.
- Go doc comments on every exported symbol, in prose, saying what the thing is
  for and what breaks without it.
- British spelling in prose (`normalise`, `behaviour`).
- Commit messages have real bodies explaining the reasoning, wrapped at ~72
  characters. Look at `git log` before writing one.
- Migrations are dense-numbered from 1 and never edited once applied anywhere.

## Deploying

`flyctl deploy` builds from the working directory, so the demo can end up ahead
of GitHub. Push first.

Adam wants commits **pushed** as soon as the work is verified — no asking, no
feature branch, straight to `main`, while the project is pre-release.
