# Changelog

Jetway is pre-1.0: the API moves when the evidence says it should. Most of
what is fixed below was found by [wholesky](https://github.com/adamf/wholesky)
driving hundreds of embedded jetway assemblies through a simulated day of
global airline traffic -- the widening exercise surface is the test plan.

## v0.1.150 — A goroutine that reads a link never waits for a writer, and the wait before a dial starts again after a link that was up
- `pkg/transport`: a link reads 1 frame and calls its handler before it
  reads the next. A handler that answered on a link with a full outbox
  waited for room, as much as 5 seconds (`SendTimeout`), and the link was
  not read in that time. 2 ends that both answered, each with a full
  outbox, waited for each other for the whole timeout. When room came
  before the timeout, no send was refused and the reader read at the
  pace at which the other end read, with no bound. A switch that paces
  its readers could then not write 1 frame to such a peer in 30 seconds,
  and closed the link.
- `pkg/transport`: the rule now. A goroutine that reads a link never
  waits for a writer of any link. The read loop of a link gives its
  handler a context with a mark (`WithNoWait`, `IsNoWait`). A send with
  that context (`Outbox.SendFrom`, `Link.SendFrom`, and `Send` of
  `Client` and `Server`, which dropped the context before) is queued if
  the outbox has room and is refused at once with `ErrCongested` if it
  has none. The outbox is not marked as congested for it. A send with no
  mark waits as before: that wait is the back-pressure of a program that
  makes traffic and of the drain of a spool.
- `pkg/ingress`, `pkg/matip`: the TCP listener, the MATIP listener and
  the MATIP client give their handlers the mark, and their sends pass
  the context down (`matip.Session.SendFrom`).
- `pkg/egress`: a pass of the router has the mark too, because 1
  goroutine serves the backlogs of all peers. A link that is full
  refuses the message of the pass at once, and the pass goes on with the
  next peer. What a link refuses is in the backlog of its peer, in its
  band and in the order in which it came, and a message that comes later
  goes behind it.
- What it costs. A node with the spool off answers in its reader. A
  burst of answers that is larger than the outbox of the link and
  `max_queue` together has the rest refused (`ErrQueueFull`,
  `jetway_egress_refused_total`), and a full backlog keeps its most
  urgent messages. Before, the reader waited and the partner was slowed.
  A node with the spool on does not answer in its reader, and nothing
  changes for it. `docs/production-gcp.md` has the paragraph.
- A gateway whose sender is a link client with no router has no backlog.
  It loses an answer that the link refuses: the answer is undeliverable
  in its log, and nothing sends it again. The cure is an `egress.Router`
  as the sender of the gateway, with the client as the sender of the
  router's peer. The demo carrier (`pkg/demo`) and `cmd/carriersim` were
  such gateways, and now have the router.
  `TestAnAnswerMadeWhileTheOutboxIsFullIsSentWhenTheLinkHasRoom` and
  `TestADemoCarrierHasItsBacklogWhenItsLinkIsUp` (`pkg/demo`) hold it
  for the demo carrier. `demo.LinkRetry` is the retry policy of its
  link.
- The counters. A send that an outbox refuses is in
  `jetway_outbox_congested_total` and in `jetway_egress_attempts_total`
  with `result="error"`. A send is in `result="ok"` only when the link
  took the message. A message that a full backlog does not take is in
  `jetway_egress_refused_total`, and one that gives its place to a more
  urgent one is in `jetway_egress_abandoned_total`.
- `pkg/transport`, `pkg/matip`: the wait before a dial (`Redial`) is 200
  milliseconds, then 2 times as long each time, and 15 seconds at the
  most. It doubled after each session and never started again: a client
  whose link had dropped 7 times waited 15 seconds before each dial
  after that. A link that was up for as long as the wait before its dial
  now starts the wait again from 200 milliseconds. A listener that
  accepts a link and closes it at once keeps the doubled wait. `Client`
  of both packages measures the link on a clock that a test can hold.
- Tests of `pkg/transport`:
  `TestTwoEndsThatAnswerWithFullOutboxesDoNotWaitForEachOther` (2 ends
  of 1 link, both outboxes full with 8 frames, each answer comes back at
  once), `TestAReaderThatAnswersIsNotPacedByItsOwnWriter` (10 frames
  against an end that reads 1 frame each second),
  `TestTheReaderOfADiallingEndNeverWaitsOnAPeerThatStoppedReading` (200
  frames read while no answer is read),
  `TestASendWithNoMarkWaitsAndASendOfAReaderDoesNot`,
  `TestTheWaitBeforeADialDoublesToItsMost`,
  `TestALinkThatWasUpAsLongAsTheWaitBeforeItStartsTheWaitAgain` and
  `TestAClientWaitsByHowLongItsLinkWasUp` (waits of 200, 400, 200 and
  400 milliseconds). `TestReaderNeverWaitsOnAPeerThatStoppedReading` has
  a send timeout of 1 minute in place of 200 milliseconds: the reader no
  longer waits 1 time.
- Tests of the other packages:
  `TestTheReaderOfATCPListenerNeverWaitsForItsWriter` and
  `TestTheReaderOfAMATIPListenerNeverWaitsForItsWriter` (`pkg/ingress`),
  `TestTheReaderOfAMATIPClientNeverWaitsForItsWriter` and
  `TestAMATIPClientWaitsByHowLongItsSessionWasUp` (`pkg/matip`),
  `TestAReaderThatAnswersABurstHasTheRestRefusedByBand` (`pkg/egress`:
  of 20 messages 5 are sent, 6 wait, 6 are refused and 3 are given up
  for a more urgent one, and the wire has the 11 in order),
  `TestAMessageOfAReaderThatIsRefusedKeepsItsPlace` and
  `TestWhatANodeSendsFromItsReaderHasTheMarkOfAReader` (`pkg/node`). A
  test of a reader has a send timeout of 1 minute: 1 wait fails it.
- Not done: the frames that wait in the outbox of a link when the link
  closes are not written, and the log has them as sent. That needs the
  acknowledgement above the link that the roadmap names (BATAP).

## v0.1.149 — The recovery solver says the minute of a hold, and takes an aircraft from an earlier flight that costs less to lose
- `pkg/recovery`: a plan holds a flight to a minute, and the simulation
  flies a held flight at the place of that minute among the flights: its
  aircraft and its crew can fly other flights first. The plan did not say
  the minute. A caller that carried the plan out had only the minutes of
  the delay, worked the flight at the place of its scheduled time, and
  had no aircraft for it. `FlightPlan.Held` is the minute. `Flight.Held`
  gives a problem the hold that the day has already: the plan begins
  with it, so the day with no move is the day that was carried out. A
  flight that has left has no hold.
- `pkg/recovery`: the search gave a flight in trouble an aircraft that is
  at its airport when the flight leaves (`there`). An aircraft that left
  the airport earlier on a flight of its own was not tried, so a flight
  with many passengers did not get the aircraft of an earlier flight
  with none. The search now also tries up to 2 such aircraft for a
  flight (`leaving`, `maxLeaving`). An aircraft is tried only when the
  flights that it gives up, which are its flights from that visit on
  that fly, cost less to lose than the flight: the cost of the cancelled
  flight and `Costs.NoSeat` for each passenger (`lose`). A flight that
  has left is not given up, and the aircraft that `there` gave are not
  given again.
- Tests: `TestAFlightThatIsHeldFliesAtThePlaceOfItsHold` (a flight held
  to 750 for its own aircraft, 25,500 where the day with no move costs
  50,000, and the same day when the problem has the hold) and
  `TestAnAircraftLeavesAFlightThatCostsLessToLose` (1,300,000 where the
  search found 2,800,000; flights given up that cost more, and the plan
  is the day with no move at 1,800,000; a flight that has left; 10
  aircraft at 1 station). Each other figure of each test of the package
  is as it was.
- The time, by `RECOVERY_SIZES=1` on a machine under load, for 5,000
  flights with the descent alone: 26,942 plans worked out in 31.7 s
  before and 27,436 in 27.6 s after, which is 1.8 % more plans. The plan
  of that day costs 23,890,220 before and 23,903,958 after. For 2,000
  flights it costs 11,246,568 before and 11,163,780 after.

## v0.1.148 — The recovery solver holds a ferry to the pilots of its aircraft, and a partner whose link comes up again has its backlog at once
- `pkg/recovery`: a ferry had pilots at each airport, 45 minutes or the
  caller's `FerryNotice` after the present. The problem had no means to
  say when pilots can be with an aircraft, or that none can come. A plan
  could have a ferry from a station that has no crew base and no flight
  that brings a crew. The caller's own plan of the day then refused the
  ferry, and the day was not the day that the plan said.
- `pkg/recovery`: an aircraft now says it, with 2 fields of data, so a
  problem with them can be written to a file. `Aircraft.FerryFrom` is
  the first minute at which the aircraft can leave `At` as a ferry,
  because its pilots are with it then. 0 is `Now` and `FerryNotice`, as
  before. A value under 0 says no pilots can come to the aircraft at
  `At`: it flies no ferry from there, before a flight and at the end of
  the day. A ferry does not leave before `Now`.
- `pkg/recovery`: `Aircraft.FerryRide` is the ID of the flight of the
  problem that brings the pilots to `At`. The ferry then leaves
  `Problem.Sit` minutes after that flight lands in the plan, which is
  the wait of a crew of `Crews` that rides a flight, and no earlier than
  `FerryFrom` gives. It does not fly when the plan does not fly that
  flight, or does not fly it before the flight that the ferry is for. A
  minute alone cannot say that: a plan can cancel the ride, hold it, or
  give it to the aircraft that waits for the pilots. A name that is no
  flight of the problem says no pilots come.
- `pkg/recovery`: the simulation holds the 2 places of a ferry to the
  fields (`ferryOut` in `eval.go`), and the search offers no ferry that
  the problem forbids (`grounded` in `search.go`).
- `pkg/recovery`: the fields are of the aircraft where it stands. After
  the aircraft has flown a flight of the problem, a ferry of it leaves
  after the turn and the notice at each airport, as before. The solver
  does not know the pilots of an aircraft after a flight: a crew of
  `Crews` is of its flights and goes on with its duty on another
  aircraft.
- Tests (`pkg/recovery/ferryfrom_test.go`), with minutes and costs worked
  by hand: an aircraft with no pilots and a flight at another airport
  (the flight is cancelled, 10,100 where the plan with a ferry costs
  4,100); pilots from a minute later than the notice (the ferry leaves at
  560 and the flight at 640, 6,600); a minute before the present (the
  ferry leaves at the present); the ferry at the end of the day (it
  flies when it lands at the last minute of the day, and not 1 minute
  later); 2 aircraft that change their flights with a ferry; pilots who
  ride a flight that is on time, late, cancelled, later than the flight
  of the ferry, or that flight itself; and the simulation alone with the
  decision of a ferry made by hand. With the fields empty each figure of
  each test of the package is as it was.
- `pkg/egress`: a partner's link dropped and came up again, and the
  router did not send the backlog of that partner. The next send was at
  the time that the last failed send had set. The backoffs of a link
  that is down double from 2 seconds to 5 minutes, and nothing told the
  router that the link was up. Each new message went behind the backlog
  with no send. A busy partner filled its backlog to `max_queue` in that
  time, and the backlog refused or gave up its least urgent messages
  with the link up. A run of wholesky with 8 carriers found it.
- `pkg/egress`: `Router.LinkUp` tells the router that the link of a peer
  is up. The messages that wait for the link go out in the next pass,
  which starts at once: the most urgent band first, and a band in the
  order in which its messages came. The backoff of the link starts again
  from its first step. A message that comes while the backlog goes out
  is behind it and is sent in its turn. A send that fails after the
  link came up is a send on a link that is down. The backlog stays
  whole, and it waits the first backoff and then 2 times as long.
- `pkg/egress`: a sender says which link has its messages (`Linked`, and
  the field `Link` of `SenderFunc`). The sender of a `tcp_accept` peer
  names the link of that peer, and the sender of a `via` peer names the
  link of the peer that it goes through. `LinkUp` sends the backlog of
  the peer of the link and of each peer that is reached through it. A
  peer that the router reaches with a send of its own (`tcp_dial`,
  `https_post`, `filedrop`) has no such link. `LinkUp` changes nothing
  for it, and its backlog waits for the backoff as before.
- `pkg/ingress`, `pkg/node`: the TCP listener and the MATIP listener
  have a hook `OnUp`, which they call when a peer has a new link. The
  node gives the `LinkUp` of its router to both listeners and to each
  link that it dials (`link_dial`).
- `pkg/egress`: the new counter `jetway_egress_flushes_total` counts,
  for each peer, the backlogs that went out because the link came up.
  The log has 1 line for them (`a link is up: its backlog goes out`).
  `jetway_egress_refused_total` and `jetway_egress_abandoned_total` no
  longer rise for a peer whose link is up and takes messages.
- Tests of `pkg/egress`, on a clock that the test holds. A link refuses
  the sends of seconds 0, 2, 6, 14, 30 and 62, and the next send is at
  second 126. The partner dials again at second 85.
  `TestALinkThatIsUpAgainHasItsBacklogAtOnce`: 3 messages of 2 bands go
  at second 85, the urgent one first, and a send that fails at second 90
  is tried again at second 92.
  `TestMessagesThatComeAfterALinkIsUpAreSentAndNotGivenUp`: with a
  backlog of 20 at the most, the 40 messages of seconds 86 to 125 are
  sent when they come. Before, 14 went behind the backlog, 26 were
  refused, and none was sent.
  `TestALinkThatIsUpAndFailsAtTheFirstSendKeepsItsBacklog`: the 3
  messages stay, and the next sends are at seconds 87 and 91.
  `TestAPeerThatTheRouterDialsKeepsItsBackoff`: the first send is at
  second 126. `TestAPeerThatIsReachedThroughALinkGoesOutWithIt` and
  `TestALinkThatIsUpWithNoBacklogChangesNothing` hold the rest. Each
  fails with its condition taken out.
- Tests of `pkg/node`, on loopback, with a first backoff of 1 hour:
  `TestAPartnerThatDialsAgainHasItsBacklogAtOnce` (a TCP listener, and a
  peer through the link), `TestALinkThatThisNodeDialsHasItsBacklogWhenItIsUp`
  and `TestAPartnerOnAMATIPSessionHasItsBacklogWhenItIsUp`.
- Not done: a link reads 1 frame and calls its handler before it reads
  the next. On a node that is not a relay, a handler that answers on a
  link with a full outbox waits as much as 5 seconds for room
  (`transport.SendTimeout`), and for that time the node does not read
  the link. A node with the spool on does not answer in its reader. The
  client of a link (`transport.Client`)
  waits 2 times as long before each dial, to 15 seconds, and that wait
  does not start again after a link that was up.

## v0.1.147 — A carrier divides its record when a partner says that it divided its booking
- `pkg/gateway`: a partner that divides a booking sends a carrier with an
  EDIFACT link a divide advisory: a PAOREQ with an EQN and the locators
  of the 2 halves, the passengers who moved and the seats of the record
  that they moved to (`padis.BuildDivide`). The receiver had no path for
  it. The advisory was applied as an ordinary request to the 1 record
  that the carrier holds for the whole party, and the segment took the
  seats of the half that moved. A party of 3 that was divided into 2 and
  1 left the carrier with a record of 1 seat. The inventory still counted
  3 seats, which is right: nobody gave a seat back. So 2 passengers had a
  seat in the count and no booking that held it.
- `pkg/gateway`: the receiver now divides its own record the same way
  (`pkg/gateway/divide.go`). The passengers whom the advisory names move
  to a new record, which has the partner's locator for its new half.
  Each half holds the seats of its own passengers, and the seats of the 2
  halves are the seats of the record before. The inventory is not asked
  and not told: no seat is sold and none comes back. The store records
  the division in 1 write (`DividePNR`), with the event `split` on the
  record that stays and `split_created` on the new one.
- `pkg/gateway`: an advisory that names a passenger whom the record does
  not have is refused, and the record stays as it was. An advisory never
  makes a record: before, such a message made a booking with a request
  for a seat.
- Tests: `TestACarrierDividesItsRecordWhenASystemDividesIts` (a record of
  3 passengers and 3 seats: after the advisory it has 2 passengers and 2
  seats, a new record has the third passenger and 1 seat, and the same
  interchange a second time is a duplicate) and
  `TestADivisionOfAPassengerWhoIsNotInTheRecordIsRefused`. Each fails
  with the new branch taken out.
- Not done: the partner is not told the locator of the carrier's new
  record. Its half that moved still carries the locator of the record
  that it was divided from, so a later message about that half names
  both records at the carrier. An advisory that comes again with a new
  control reference is refused, because the passengers that it names are
  no longer in the record. A carrier with a teletype link is not told of
  a division: the divide of AIRIMP is not built.
- Found by wholesky: in a world that sells for a day, a reading of the
  bookings against the inventories had 1 flight of 120 to 400 with more
  seats in the count than its bookings held. Each was the leg on a
  carrier with an EDIFACT link of a party that a distribution system had
  divided.

## v0.1.146 — A security fix: a link speaks for its own carrier, a switch bounds the copies of a message, and a node with an admin token guards each read
Each change of this version is one that a node in production meets. The
last item says what to set to keep what a node had.
- `pkg/gateway`, `pkg/config`: a link speaks for the carrier of its own
  peer. A schedule message, an availability message and a reply to a
  request are the words of a carrier. Before, the node compared the
  carrier that such a message names with nothing: a partner with a good
  link of its own cancelled another carrier's flight in the node's book
  with an ASM, opened another carrier's flight for sale with an AVS, and
  confirmed a segment that the other carrier had not answered. Now the
  node refuses such a message from a link that does not speak for the
  carrier, with the counter `jetway_spoke_for_refused_total` and a line
  of the log that names the link and the carrier. The check is before
  the relay, so a switch makes it for the traffic that it passes on. A
  request, a cancel by the seller and a status that the seller holds
  are not the carrier's words, and pass as before. The new key
  `speaks_for` of a peer is a list of carriers, or `"*"` for each
  carrier: a link to a switch or to a network has it. A message is
  refused whole when 1 of the carriers that it speaks as is not the
  link's. On a link that names no carrier, the sender of a message of
  ticket control, or of the answer to a through check-in, is the party
  that speaks, and is held to the link's carriers in the same way.
- `pkg/gateway`, `pkg/typeb`: a switch sends 1 copy of a message for
  each address that it names, 1 time, and refuses a message with more
  than 32 addresses (`routing.max_addresses`). Before, 1 message of
  200 KB that named 1 address 10,000 times made 10,000 sends to that
  subscriber's link, 1.9 GiB, and 10,001 lines of the log. The figure 32
  is from memory of the practice of the Type B networks and was not
  read on a page for this version.
- `pkg/gateway`: a message has the bound of its format: 65,536 bytes of
  Type B and 16,384 of AFTN (`routing.max_typeb_bytes`,
  `routing.max_aftn_bytes`). The formats give 4,096 and 2,100, and a
  link that follows them can set those. The bound of a frame, 4 MiB,
  was the only bound, and the work of a message is not linear in its
  size: the apply step of a sell of 256 KiB took 68 s. At the new bound
  it is about 4 s. The step itself is not changed.
- `pkg/egress`, `pkg/notify`: the `https_post` egress and the HTTP sink
  of the notices follow no redirect. A partner that answered 307 had
  the message posted again at the address that it gave, which could be
  the node's own console on loopback. No redirect at all, and not only
  none to another host: the address of a partner is in the
  configuration, and an answer of the partner does not change it.
- `pkg/node`, `pkg/transport`, `pkg/egress`: a `tls` block on a
  `link_dial` egress is the TLS of the link. Before, the block was read
  and not used: the node dialled in the clear and sent the hello with
  the token of the link. A `tcp_dial` egress with a `tls` block now
  names the server in its handshake: before, each handshake failed.
- `pkg/api`, `pkg/config`: with an admin token set, each request of the
  API needs it. Before, the stream of events, the insights, the
  operations desk, the departure control, the status, the flights and
  the availability answered with no token, and the stream has each
  record that changes. `http.open_reads` names the reads that stay
  open for a public board. A request that changes the node and that a
  browser marks as from another site is refused, with or without a
  token: a page of any site posted to a console on loopback.
- `pkg/store`: the retention of the view of 1 system deletes the
  records of that system. Before, it dropped the partitions of the
  database, and the admin token of 1 tenant deleted the records of each
  tenant at `POST /api/admin/retire`. The store with no node drops the
  partitions, as before.
- `pkg/gateway`: the AFTN relay does not send a message back down the
  trunk that it came on: the switch at the other end has delivered it.
  A link that is no trunk can have 2 units behind it, and a message from
  1 to the other goes back down it, as before. The sequence check
  follows 4,096 channels with names of 8 letters at the most. `pkg/ingress`: a listener goes on
  after an error of accept, with a wait of 5 ms to 1 s. Before, 1 such
  error ended the listener for the life of the process.
- What a user of an older version sets to keep what the node had.
  - A node behind a switch or a network: `speaks_for: ["*"]` on the
    peer of that link, or the list of the carriers whose schedules,
    availability and replies come down it. Without it the node refuses
    each of them from that link. A direct link to a carrier needs
    nothing when its peer has that `carrier`.
  - A switch: `speaks_for` on each trunk to another switch, and on each
    link of a system that passes on what carriers send.
  - A node whose partners send more than 32 addresses in a message, or
    a Type B message over 64 KiB: `routing.max_addresses`,
    `routing.max_typeb_bytes`.
  - A node with an admin token and a public board: `http.open_reads`
    with the reads of the board, from `/api/status`, `/api/flights`,
    `/api/availability`, `/api/stream`, `/api/insights`, `/api/ops`,
    `/api/dcs/`. The console's own page has no place for the token, and
    reads nothing of the API on a node with a token and no such list.
  - A partner endpoint of `https_post` that answers with a redirect:
    its final address in the configuration.
  - A `link_dial` peer with a `tls` block: the files of the block must
    be there, and the far end must take TLS. The node does not start
    without the files.
  - A node that ran the retention for a whole shared database through 1
    system's API: the retention of the store with no node, which
    `jetwayctl retire` of the deployment's own node does.
- Not in this version: the duplicate key that a forged origin and
  number take from the true message, the MATIP listener's limits, and
  the text of pkg/tfm/route.go that grows line by line.

## v0.1.145 — The lookups of the PostgreSQL store read the keys of a record, the parser of availability status messages reads a line with a scanner, and the snapshot of a flight in departure control is a copy field by field
- `pkg/store`: the write of a record cost too much. Each lookup asked for
  the records whose whole state contains a part, and a GIN index
  (`pnr_state_idx`) held each path of each state. In a load of 20,000
  records of 1.2 KB the rows took 0.5 seconds, the 8 other indexes of the
  record table 1.9 seconds together, that index 2.5 seconds, and the
  event of each record 2.2 seconds. A world that writes the bookings of
  its day at each midnight wrote 21,200 records a minute, and its books
  were not there for that time.
- `pkg/store`: a record now has its keys in the column `pnr.keys`: 1 short
  string for each flight and date, each carrier and date, each ticket
  number and each locator of another system that it holds.
  `pkg/store/keys.go` and `docs/scaling.md` have the form of each key. A
  GIN index of the keys (`pnr_keys_idx`) takes 0.4 seconds for the load
  of 20,000 records. Each figure of a GIN index has the work that the
  index puts off in its pending list. `LoadPNRs` of 100,000 records of a
  simulated carrier took 35 seconds and takes 25, the middle of 3 runs
  each in turn: 170,000 records a minute are 240,000. The lookups by
  flight, by ticket number and by
  locator, the reads of a day and the count of the seats sold read the
  keys. A key narrows, and the function that decided before decides
  still. On 438,213 records the lookup of a flight with 65 bookings reads
  25 pages where it read 68, and the planner has statistics for the keys,
  which it did not have for a part of the state.
- `pkg/store`: the column of the keys has the collation `"C"`, and its
  index compares the bytes of 2 keys. With the collation of the database,
  `en_US.UTF-8` in the measure, the index of the keys took 2.9 seconds
  for the 20,000 records, more than the index that it takes the place
  of, and `LoadPNRs` was not faster: 35, 51 and 59 seconds against 35, 36
  and 40. A key is matched whole, so the order of the keys means nothing
  to a lookup.
- `pkg/store`: 2 answers of the PostgreSQL store change, and each was a
  fault. A flight number is 1 flight with any count of leading zeros: the
  lookup asked for 3 spellings, and a record with the number 00007 was in
  the day of its carrier and not on its flight
  (`TestAFlightNumberIsOneFlightWithAnyLeadingZeros`). A wire date is 1
  date in capitals and in small letters: a segment with the date 24jan
  was in no answer by day or by flight
  (`TestAWireDateInSmallLettersIsFound`). The store in memory had both
  right.
- `pkg/store`: 2 migrations. Migration 0010 adds the column, the function
  `jetway_pnr_keys`, 2 triggers and the index of the keys, and drops
  `pnr_state_idx`. It reads no row and took 0.4 seconds. Then the store
  fills the keys of the records that are there, 1 partition in 1
  transaction (`fillPNRKeys`), and migration 0011 records that the fill
  is done. On 438,213 records the 3 steps took 2 minutes 45 seconds on a
  machine with other work: about 6 to 7 minutes for each million
  records. The fill is nearly all of it, and the write of each row again
  is nearly all of the fill: the collation of the keys changed it by 4
  seconds.
- `pkg/store`: what the migration locks. Migration 0010 takes the lock of
  a change to the table for less than 1 second. The fill writes each row
  1 time: a reader is not stopped, and a writer of a row waits until the
  fill of that row's partition ends. No lock is held from 1 partition to
  the next, and a fill that stops goes on at the next start. The table
  holds the old copy of each row until a vacuum: 620 MB were 1,286 MB.
  Run the migration from a job of its own before the new version serves,
  as for migration 0008. A store answers no lookup before its migration
  ends.
- `pkg/store`: the store sends the keys with each row that it inserts,
  and a trigger makes them again in the database when the state of a row
  changes, 30 microseconds a row. A process of an older version that
  still runs writes records that the lookups find: a second trigger fills
  the keys of a row that comes with none. Its own lookups have no index
  after migration 0010 and read each record of the node: stop it.
  `TestTheKeysOfARecordAreTheSameInGoAndInSQL` holds the 2 functions that
  make keys to 1 answer. The trigger of an INSERT runs after the row and
  only for a row with no keys: a trigger before each row stops `COPY` from
  writing its rows many at a time.
- `pkg/store`: `pnr_state_idx` is dropped, and nothing in jetway reads it.
  Built in 1 step it was 181 MB for 438,213 records, where the index of
  the keys is 79 MB. A user who has queries of their own on the state makes it again
  with `CREATE INDEX pnr_state_idx ON pnr USING gin (state jsonb_path_ops);`
  and pays its cost at each write.
- `pkg/store`: the triggers need PostgreSQL 13: a row trigger on a
  partitioned table.
- `pkg/store`: not changed. Each record has its event, also in a load: a
  record with no event breaks a promise of the store, and the event is
  now the largest part of a load. A lookup is planned at each call when
  its statement is not prepared (`docs/scaling.md`). `PNRsOnDate` and
  `ExportPNRs` sort whole records.
- `pkg/store`: migration 0011, which says that the keys are filled,
  refuses while a record has no keys, and names their count. A lookup
  reads the keys only, so a record with none is a record that no lookup
  finds. The store's own fill leaves none. The check is for a database
  that is migrated by hand, and for a fill that a later change breaks
  (`TestTheMigrationDoesNotSayFilledWhileARecordHasNoKeys`).
- `pkg/avs`: `Parse` read each line with regular expressions: 1 for a
  flight line, 1 for a self-contained line and 1 for each status token.
  It matched a line 2 times, 1 time for its unmapped codes and 1 time by
  its recognizer, and each match made a slice. A carrier sends the
  availability of each flight in each round, and each system that hears
  it parses each line. In a world of 6 carriers and 5 distribution
  systems `Parse` was 17 in 100 of the processor samples of the start.
- `pkg/avs`: each of the 3 forms now has a scanner that takes the same
  lines as its expression and gives the same fields. The tokens of 1
  status line share the key of their flight, which is made 1 time. For
  the availability of 200 flights in 12 classes, `Parse` takes 1.4 ms
  where it took 4.8 ms, and makes 1,014 allocations where it made
  14,223 (`BenchmarkParse`). The entries and the diagnostics are the same.
- `pkg/avs`: the expressions are in the tests as the reference.
  `TestTheScannersReadALineAsTheExpressionsDo` holds the scanners to them
  on 300,000 lines, `TestParseReadsATextAsItDidWithTheExpressions` holds
  `Parse` to the parser that it was on 20,000 texts, and
  `FuzzParseAgreesWithTheExpressions` does both for a text that the
  fuzzer makes.
- `pkg/dcs`: a station gives each caller a snapshot of the flight: at
  each acceptance, at each boarding, at each read of a flight. The
  snapshot was made by writing the flight as JSON and reading it back,
  the whole name list each time. For the passengers of 1 flight the work
  grew with the square of their count. In a world of 6 carriers
  `Flight.snapshot` was 11.6 in 100 of the processor samples of 5 minutes
  of a day.
- `pkg/dcs`: the snapshot is now a copy field by field. It is the flight
  that the JSON gave: the counters of the next passenger and of the next
  boarding sequence and the seats that are occupied are worked out from
  the passengers, and a list or a table with nothing in it that the JSON
  left out is no list. For a flight of 300 passengers a snapshot takes
  0.20 ms where it took 2.74 ms, and allocates 202 KB where it allocated
  357 KB (`BenchmarkSnapshot`).
- `pkg/dcs`: the tests of the package check each snapshot that they make
  against the copy by JSON, and that it has no part of its flight
  (`snapshotCheck`, set in `snapshot_test.go`). A field that is added to a
  flight and that the snapshot does not copy fails them.

## v0.1.144 — A metrics registry gives back the way to take a hook out, and a node that is closed is let go
- `pkg/metrics`, `pkg/node`, `pkg/inventory`: a process that built and
  closed a node kept the node for as long as it ran. `Registry.OnCollect`
  puts a callback in the registry, and the registry had no way to take a
  callback out. `metrics.Default` is a variable of the package. A node
  puts 2 callbacks in it at `Start`, for the availability cache and for
  the retry queue with the spool, and each holds the node: its gateway,
  its availability cache, its store. `Inventory.Publish` puts 1 more, and
  it holds the inventory with what its `Capacity`, `Authorized` and
  `Network` can reach. A long process that closes nodes, a host of many
  carriers or a test suite, grew by each node that it ever closed. A
  simulator that booted and stopped 10 worlds held the 10 worlds.
- `pkg/metrics`: `OnCollect` now returns a function that takes the
  callback out. A caller that does not use the result compiles as before,
  and keeps the fault. `Registry.Hooks` is the count of the callbacks.
- `pkg/inventory`: `Publish` returns that function. Call it when the
  inventory is no longer used. The last values of the 3 gauges stay on
  the page.
- `pkg/node`: `Close` takes the node's 2 callbacks out of the registry.
  `TestANodeThatIsClosedLeavesNoHookAndIsLetGo` builds, starts and closes
  5 nodes: the registry has the callbacks that it had before, and weak
  pointers to the nodes and to their gateways are nil after a
  collection.
- These 3 were each caller of `OnCollect` in jetway.
- `internal/scenario`: the scenario "ticketing-deadline" wrote a record
  with the version that it read after the carrier's answer, 1 time. The
  gateway can write the record after that answer, and the write was then
  refused: `store: version conflict`. The scenarios are also the load
  generator (`jetwayload`), so a run under load met it. The scenario now
  reads again and writes again, as a client of a store with versions
  does.

## v0.1.143 — A security fix: 1 message does not end a node, a count of a message has a bound, and a request for seats does not go below 0
- `pkg/dcs`, `pkg/node`, `pkg/spool`: this is a security fix. A passenger
  name list of 86 bytes ended the process. A name with the element `.L/`
  and no locator after it made an index out of range in the departure
  control, and no code of a node recovered a panic. A node reads each
  link on a goroutine of its own, so 1 message of 1 partner stopped the
  node for each partner. With the spool, which is on by default, the
  list was acknowledged first, and the drain met it again at each start.
  The element is now read as no locator. A node gives a panic in the
  handling of 1 message back as the error `node.ErrPanicked`: the link
  of the message closes, as for each message that is not accepted, and
  the counter `jetway_ingest_panics_total` counts it. The drain of the
  spool moves such a message to the directory `poison` beside the queue
  with `Spool.Quarantine`, logs it, and handles the next message.
- `pkg/pnl`, `pkg/baggage`, `pkg/iatci`, `pkg/dcs`: a count of a message
  has the bound of its digits. The party of a name item is 99 at the
  most (`pnl.MaxParty`), the part number of a list 999 (`pnl.MaxParts`),
  the count of a tag element 999 (`baggage.MaxTagCount`), and the pieces
  and the weight of a passenger's bags 99 and 9,999 (`iatci.MaxPieces`,
  `iatci.MaxWeight`). Before, the departure control made 1 passenger, 1
  alert or 1 bag for each of a count with no limit: a list of 87 bytes
  with the name item `100000SMITH/JOHN` made 100,000 passengers and
  allocated 217 MiB, and a count of 20 digits was read as the largest
  integer. A list or a bag message with a count over its bound is not
  parsed. Pieces or a weight over the bound are read as none. The
  station holds a list that a program made to the same bounds.
- `pkg/gateway`, `pkg/inventory`, `pkg/padis`: a request for more seats
  than an integer can add to the seats sold was confirmed, and each
  later request after it. The inventory compared the sum of the seats
  sold and the seats asked with the capacity, and the sum went below 0:
  an EDIFACT request with the quantity 9223372036854775807 on a flight
  of 5 seats came back `HK`. The inventory now compares the seats that
  are left with the seats that are asked. A quantity of an EDIFACT
  request over 999 (`padis.MaxSeats`) is not read.
- `pkg/ingress`: the hello frame has a bound of 4 KiB. Before, a hello
  listener read it with the bound of a message. A stranger with no
  token sent 4 bytes, and the listener allocated 4 MiB and kept it for
  the 10 seconds that a hello may take, on each connection.
- `pkg/mvt`, `pkg/dcs`: the supplementary information of a movement
  message and the text of a service of a passenger service message are
  cut at 4,096 bytes, the size of a Type B message. Each line was added
  to a new copy of the text: a movement message of 400 KB took 21 s and
  allocated 6.4 GiB.
- `pkg/node`: a node whose `http.admin_token` names a variable of the
  environment that is not set, or is empty, does not start. Before, the
  token was empty, the API had no guard, and the warning of an open
  console was not logged, because it read the text of the configuration.
- `pkg/gateway`: the carrier, the flight number, the booking class and
  the 2 points of a booked segment are letters and digits. Before, a
  flight number with line breaks in it, in an NDC order or in a request
  to `POST /api/book`, made more lines of the Type B sell that the node
  sent to the carrier: a second segment, a locator, a remark.
- What a user of an older version does. Upgrade: a partner that can
  send 1 Type B message to a node with a departure control can stop it.
  A node that was stopped by such a message and has a spool starts
  with this version, and the message is then in `spool/poison`. An
  alert on the depth of the spool does not count that directory: look
  at it, or at `jetway_ingest_panics_total`. A partner that sends a
  name item with a party over 99, a part over 999 or a tag count over
  999 has its message refused. A configuration with `admin_token:
  $NAME` needs the variable set before the node starts. A seller that
  sent a flight number with a space or a hyphen sends it without.
- Not in this version. A switch still sends 1 copy of a message for
  each address with no limit, the apply step of a sell is still
  quadratic in its segments, and the MATIP listener has no limit of
  connections. docs/security.md of wholesky has the list.

## v0.1.142 — A class that is forced open sells to the authorised capacity of its cabin and not past it

- `pkg/inventory`: a request is not confirmed over the authorised
  capacity of its cabin, whatever the status of its class. An analyst
  can force the status of a class of 1 flight (`SetOverride`). A class
  with a forced status that confirms answered each request with that
  status and counted its seats with no look at the cabin: seat 11 of a
  cabin of 10 was KK, and each seat after it. The availability showed
  such a class as open with no count, also when the cabin was full. A
  forced status that confirms now opens the class and does no more. The
  request is not held against the class's ladder, the classes that
  never sell or the bid price, and it is held against the authorised
  capacity of the cabin as each request is. At that capacity a request
  goes to the waitlist while the waitlist has room, and is then
  refused. The availability and the analyst's view (`Departure`) show
  the seats that the cabin has left. A request in a class that is
  forced open for a flight that the carrier does not fly is answered
  UN and counts no seat: it was confirmed and counted.
- The rule is of the sale, and not of the count. Revenue management can
  put the authorised capacity under the seats that are sold, and a
  smaller aircraft can have fewer seats than are sold. The cabin is
  then over its capacity, the count says so, and no request is
  confirmed until it is under it again. The inventory takes no seat
  from a passenger. A sale over the authorised capacity that a member
  of staff forces for 1 passenger is a move of its own, with its actor
  and its own count: this inventory has no such move, and a status of
  a class is not one.
- `pkg/inventory`: `SetOverride` gives an error for a status that is not
  an answer to a request, and the class keeps what it had. An answer is
  a reply code or a holding code: KK, KL, TK and HK confirm, US, UU, TL
  and HL put the request on the waitlist, and UC, UN and NO refuse it.
  A word that is no code, a request code and a cancellation were kept
  before, and the requester had that word as the status of the segment.
  A forced TL or HL is shown as the waitlist and a forced NO as closed:
  each was shown as open.
- `pkg/gateway`: the stand-in inventory (`Inventory`) has the same
  rule. A forced status that confirms answers a request while the
  class is under its capacity, also for a class that is never
  available. Over it the request goes to the waitlist or is refused.
- `SetOverride` of `pkg/inventory` now has a result. A caller that used
  it as a statement compiles as before.

## v0.1.141 — A lookup in PostgreSQL reads the rows that it finds, a store gives the holdings of a day, a PSM of many parts reads in each part, and a link has its label before another goroutine sees it
- `pkg/store`: the lookups of the PostgreSQL store by flight, by ticket
  number and by the locator of another system read each record of a large
  node. Each query had its containment, the order by the time of the last
  change and its limit in 1 statement. PostgreSQL keeps no histogram of a
  column whose values are wider than 1,024 bytes, and the state of a
  booking with a ticket is wider. It then expects 1 record in 100 to
  match a containment. With that figure and a limit, the planner took the
  rows in the order of the index on the node and the time of the last
  change, and tested each row until it had enough. A lookup that matches
  few rows or no row tested each record of the node. In a database with
  the books of 6 carriers, 438,213 records, the node of 1 carrier had
  245,428. The lookup of a ticket number that no record has took
  4,917 ms and read 246,251 pages. The lookup of a flight with 65
  bookings whose number has 2 spellings took 7,224 ms. A flight whose
  number has 4 digits has 1 spelling: the planner expected half as many
  matches and used the GIN index. The lookups of 100 flights of that
  carrier took 35.9 seconds, and the slowest took 5.3 seconds.
- `pkg/store`: the search of a lookup is now a subquery of its own, with
  the order and the limit outside it (`foundBy`). The planner plans the
  search for all its rows, and the GIN index finds them. The node is
  tested with an expression that no index has. The planner otherwise read
  each entry of the node in the index on the node to join the 2 sets,
  for a lookup that finds 1 row. The 2 lookups above now take 0.28 ms and
  1.5 ms, and they read 12 and 68 pages. The lookups of the 100 flights
  take 0.37 seconds. The answers and their order are the same. Each
  figure is the middle of 3 runs.
- `pkg/store`: `HoldingsReader` is new. `HoldingsOnDate` calls a function
  for each record that `PNRsOnDate` gives, with a `Holding`: the id of the
  record, its locator and its segments. It promises no order: a caller
  that needs one sorts by the id. `Mem`, `Postgres` and `Split` have it.
  A caller that counts the passengers of each flight of a day, or that
  needs the connections of a day, reads the segments and not the records.
  For the 245,428 records above PostgreSQL sends 76 MB and sorts nothing.
  `PNRsOnDate` sends 405 MB, and sorts 335 MB on disk before it sends the
  first row. Through the store the read of the holdings took 3.9 seconds
  and the read of the records 20.5 seconds, on a machine with other work.
  In memory, for 50,000 records, the 2 reads take 50 ms and 180 ms, and
  they allocate 20 MB and 66 MB (`BenchmarkMemDay`).
- `pkg/store`: not changed. `PNRsOnDate` and `ExportPNRs` promise the
  order of the ids, and the database sorts whole records for it. A lookup
  plans for about 20 ms when its statement is not prepared, because the
  planner reads each daily partition. A GIN index keeps new records in a
  list until a vacuum, and each lookup reads that list to its end: after
  a load of 30,000 records a lookup read 230 pages for each spelling.
  `SoldSeats` reads each record of a node.
- `pkg/dcs`: a PSM of more than 1 part had parts that no reader takes.
  `BuildPSM` gave the lines of a destination to the cut of the parts as 1
  block, with the class line in the body, and the cut took the line of a
  passenger's connection as an item of its own. A part could end between
  a name and its connection. The next part then began with the
  connection, and `ParsePSM` refused it: `PSM line "UA4824Y30SFO" not
  understood`. A part that began inside a class had names with no class
  line above them, so its passengers had no compartment. A flight with 30
  passengers who each have a connection and 1 service showed both. Each
  class is now a block with the destination and the class line in its
  head, and a passenger is 1 item: the name, the connection and the
  services. Each part reads alone. The lines of a message of 1 part are
  the same as before.
- `pkg/transport`: `LinkPressure` read the label of an outbox while the
  owner of the outbox wrote it. `NewOutbox` put the outbox in the list of
  the live outboxes, and the link or the session wrote `Peer` and `NoWait`
  after that. A program that reads the pressure while a link comes up had
  a data race. `NewOutboxFor` is new: it takes the label and the rule of
  a full queue, and sets them before the outbox is in the list. The link,
  the session of a listener and `LinkPressure` use it. `NewOutbox` is
  `NewOutboxFor` with no label: an owner that wrote `Peer` after
  `NewOutbox` to name the link in the pressure now calls `NewOutboxFor`. Found by the race detector in wholesky,
  where each carrier reads the pressure before each availability
  broadcast (v0.1.140 gave it that reason to).
## v0.1.140 — The messages that wait for a peer are 1 queue in order, and v0.1.139 is withdrawn
- `pkg/egress`: do not run v0.1.139 on a node that relays. It closed a
  gate for a peer whose link refused a message, and counted the attempt
  of each message that came due while the gate was closed. A send
  outside the queue that failed closed the gate again. So on a link
  that stayed congested the queue was never sent, and each message of
  it was given up after its attempts. A switch that relayed a schedule
  of 103,688 flights to 5 distribution systems, on a machine with other
  work, gave up 105,496 messages in 7 minutes on v0.1.139. On v0.1.138
  the same switch gave up none in 6 minutes and wrote 426,201 lines of
  redelivery. No such switch was flown on v0.1.139 before its tag.
- `pkg/egress`: the messages that wait for a peer are now 1 queue: the
  service bands in their order, and within a band the order in which
  the messages came. While a peer has a backlog, a new message for it
  goes behind the backlog and is not sent: before, it went ahead of the
  messages that came before it and took the room that the link had for
  them. A pass sends from the front for as long as the link takes
  messages, 512 at the most before the next peer has its turn, and
  stops at the first message that the link refuses.
- `pkg/egress`: a link that is congested (`transport.ErrCongested`) is
  tried again after 100 milliseconds, because its peer reads. A link
  that is down is tried again after the backoff of the policy, which
  doubles with each send that fails and starts again when the link
  takes a message. So a link has 1 send in each pause, not 1 for each
  message that waits.
- `pkg/egress`: a message that waits for a link has no count of
  attempts. It waits the time of the attempts of its policy (the sum of
  the backoffs: 254 seconds with 8 attempts from 2 seconds), and is
  given up when the link refuses a message at that time or later. A
  message is never given up before a send that could have taken it.
- `pkg/egress`: the backlog of a peer has at most `max_queue` messages
  (`config.Retry.MaxQueue`, 10,000 when it is not set). A backlog that
  is full takes a message only in the place of the newest message of a
  less urgent band, which is given up. If no band is less urgent the
  message is refused with `ErrQueueFull`, and the new counter
  `jetway_egress_refused_total` counts it. Before, the queue had no
  limit.
- `pkg/egress`: a message that the peer itself refuses (`ErrRejected`,
  from v0.1.139) is put aside and sent again at its own backoffs, to
  the attempts of the policy. It does not hold the messages behind it.
- `pkg/egress`: a message goes out with the mark of a possible
  duplicate only when it was given to the link before. A message that
  waited behind others goes out for the first time with no mark.
  Before, each message of the queue had the mark.
- `pkg/egress`: the log has 1 line each 10 seconds for the messages
  that wait for a peer (`messages wait for a link`, with the count, the
  messages that a full backlog refused, and what the link said), 1 line
  for the messages of a pass that went (`redelivered`), and 1 line for
  the messages that are given up together (`giving up on delivery`,
  with the count, the id of the first and why). Each message that is
  given up is `undeliverable` in the message log, as before.
- `pkg/egress`, `pkg/gateway`: the error of a send for a message that
  is in a backlog says so: `egress.Queued(err)` is true, and
  `errors.Is` finds the error of the link in it. A switch that relays
  a message to a peer with a backlog now counts the copy as forwarded
  (Type B, EDIFACT and AFTN), and `gateway.Delivery` has `Queued`.
  Before, the relay wrote the message down as one that no addressee
  could be routed, and the router sent it later. A copy that waits for
  a trunk is the copy of each addressee that the trunk serves.
- What a user of an older version does. Upgrade from v0.1.139 now, and
  from v0.1.138 or older when you can. A call of `Router.Send` for a
  peer with a backlog now returns an error although the link has room:
  the message is queued, and `egress.Queued` says so. An alert on the
  lines `redelivery failed, will retry` or `giving up on delivery after
  the configured attempts` finds no such line: use the gauge
  `jetway_egress_retry_queue` and the counters
  `jetway_egress_abandoned_total` and `jetway_egress_refused_total`.

## v0.1.139 — A link that refuses a message is tried once in a pass, and a message that is sent again is sent in the log
- `pkg/egress`: a peer that stops reading no longer has each message of
  its backlog sent at it again. A link that is down or congested refuses
  each message, not one. Before, a pass of the redelivery sent each
  message that was due, and wrote a line of the log for each. A switch
  that relayed the schedule of 432 carriers to 5 distribution systems,
  at 240 times the speed of a day, made about 125,000 attempts a minute
  for 5 minutes when those systems fell behind: 842,779 lines in 15
  minutes, and 4,710 messages given up. Now the first failure closes the
  gate of the peer for the first backoff of its policy. A message that
  comes due while the gate is closed is not sent. Its attempt counts as
  failed with the error of the link, and it waits for its next backoff
  or is given up, at the same time as before. The first message that is
  due after the gate's time is sent, and a link that takes a message is
  open again. A send that goes through outside the queue opens it also.
  A pass writes 1 line for the send that failed and 1 line with the
  count of the messages that wait. That run was not flown again with
  this version.
- `pkg/egress`: a pass that has nothing due does not read the queue.
  Each message that fails wakes the loop, and each wake read the whole
  queue.
- `pkg/egress`: within a service band, a pass sends the messages in the
  order in which they first waited. Before, a message that failed again
  went behind a message that came after it.
- `pkg/egress`: `ErrRejected` marks a failure that is of the message and
  not of the link. It does not close the gate. `HTTPSPost` wraps it for
  an answer with a client error, but not for 408, 425 or 429. A sender
  of your own that can tell a refusal of 1 message from a link that is
  down wraps it too. A failure without it is a failure of the link.
- `pkg/gateway`: a message that the router sends again is `sent` in the
  log, with the mark of a possible duplicate and no error. Before, the
  gateway gave the router no id of the message. The first send failed,
  the log said `undeliverable`, the router sent the message again, the
  partner had it, and the log still said `undeliverable`. A node that
  started again then sent each such message once more, because
  `Router.Recover` reads the log for the messages to send. The new
  interface `gateway.MessageSender` is a `Sender` that takes the id, and
  `egress.Router` is one.
- What a user of an older version does. Upgrade. Nothing in a
  configuration changes. An alert on the count of the lines
  `redelivery failed, will retry` sees fewer lines for the same outage:
  use the gauge `jetway_egress_retry_queue`, which is as before. A
  search of the log for `undeliverable` messages after an outage finds
  only the messages that were given up.

## v0.1.138 — A security fix: each answer has a content security policy, and a test reads the console's script for HTML from data
- `pkg/api`: this is a security fix. Each answer of `Server.Handler` now
  has `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`
  and a `Content-Security-Policy`. An answer that is not a page has
  `api.AnswerPolicy`, which runs nothing, loads nothing, and with
  `sandbox` gives the document no origin and no storage. The console's
  page has `api.PagePolicy` with a nonce that is new for each answer: the
  browser runs the page's own script element and no other script, no
  script in an attribute and no `javascript:` address. Before, the
  console's page and the answers had no policy, and a browser that was
  given markup in an answer could run it with the console's rights. The
  console shows names, remarks, service requests and the text of
  messages, which a person who books or a system that sends a message
  writes. It puts each into the page as text. No way to run a script
  through the console of v0.1.135 was found. The policy is the wall for
  a way that was not found.
- `pkg/api`: what a user of an older version does. Upgrade. A node with
  its console on a network that others can reach has more to lose, and
  upgrades first. An embedder that adds a script element to the
  console's page gives the element the nonce of the answer:
  `api.PageNonce` reads it from the headers. An embedder that serves a
  page of its own from `Server.Extend` sets a policy of its own for that
  page, or the page runs no script and has no style: `api.PagePolicy`
  makes one. `api.Secure` puts the headers on another server of the
  embedder.
- `pkg/api`: the console's about cards are written from constants of the
  page. Before, 1 function took their HTML as an argument. The page's
  function `esc`, which escaped nothing and which nothing called, is
  gone.
- `pkg/pageguard` is new. `pageguard.CheckPage` reads the script of a
  page and finds each place where the page writes HTML from a value that
  is not a constant, a number that the script worked out, or the result
  of the page's escape function: `innerHTML`, `outerHTML`,
  `insertAdjacentHTML`, `document.write`, an attribute for an event, a
  `javascript:` address, an address that begins with a value, `eval`,
  `import()` and a timer whose code is not a function of the page. It
  reads the constants of a sum as markup, and finds an escaped value
  that is the name of a tag or of an attribute, or a value with no
  quotes. The console has a test with it, and an embedder gives its own
  pages the same test. The package's doc says what the guard does not
  see, and `testdata` has the 99 scripts of a review, of which it finds
  84 and is right to pass 4.

## v0.1.137 — A store gives the book of a day in 1 read, and a recovery plan counts each passenger of its problem
- `pkg/store`: `DayReader` is new. `PNRsOnDate` calls a function for each
  live record that holds a segment of a carrier on a wire date. It has no
  limit, and it gives each record of the day or an error. A record is in
  the day when `FindPNRsByFlight` gives it for a flight of the carrier on
  the date: the 2 calls decide with the same functions. `Mem`, `Postgres`
  and `Split` have it. Before, a caller that needed the passengers of a
  carrier's day asked for each flight, 4,000 calls for a large carrier,
  and a call that failed lost the passengers of its flight.
- `pkg/recovery`: `Counts.Passengers` is the passengers of the day, and
  `Counts.Kept` those who fly the flights that they had. Each passenger is
  kept, moved or has no seat: `Passengers` is the sum of `Kept`, `Moved`
  and `NoSeat`, also when the limit of time stops the search. `Plan.Out`
  and `Plan.OutPassengers` are the parties of the problem that the day
  does not have, and their passengers: a party with no flight in the
  problem, or with no passenger. Before, the plan had no count of them,
  and a caller could not tell a party that was kept from a party that was
  not in the plan.

## v0.1.136 — A book in Postgres prunes by the caller's policy, and a daily partition is a day of UTC
- `pkg/store`: `Postgres` implements `Pruner`. `PruneRecords` asks the
  caller's policy about each record of 1 system, and each record that
  the policy rejects leaves with its events and its queue items.
  Messages and the records of other systems on the database stay. A
  record that another writer changes after the policy saw it stays. A
  host uses it for a retention that is not a day: a system that leaves
  the platform, a training system that starts each day with an empty
  book, a record with a later flight that the day's retirement left.
  Before, `Split.PruneRecords` gave an error for a book in Postgres.
- `pkg/store`: the cost of `PruneRecords` on Postgres is 1 read of each
  record of the system, and then 1 statement for each 5,000 records
  that leave. `RetireBefore` drops the partitions of a day and reads no
  record. On a large book, retire by day first and prune what is left.
- `pkg/store`: a daily partition of records and of events is a day of
  UTC on a server that keeps another time zone. Before, a bound of a
  partition had no zone, and the server read it in its own. West of UTC
  the row of a day did not fit the partition of that day: it went to
  the default partition, the log had "partition could not be created",
  and `RetireBefore` deleted the day row by row. In a zone with minutes
  in its offset, such as Asia/Kolkata, `RetireBefore` did not read the
  bound, and a partition was never dropped. A database in UTC is not
  changed.
- `pkg/store`: a database that has partitions with the old bounds keeps
  them. A row that does not fit a partition goes to the default
  partition, as before, and `RetireBefore` retires the old partitions
  and those rows by their days.

## v0.1.135 — An aircraft has up to 4 cabins, and a passenger with no seat moves up before down
- `pkg/pnl`: `BuildParts` begins the next part for an item that does not
  fit the room of a part with names in it. Before, the part took the
  first item that it looked at, however long: a family with ticket and
  frequent flyer numbers at the end of a part made a part of more than
  60 lines, which the network refuses.
- `pkg/pnr`: `Divide` divides the price of a record with its passengers.
  Before, the record of the passengers who moved had no price, and the
  record of those who stayed kept the price of the whole party. Each
  record now has the share of its own passengers, and the 2 shares sum
  to the price that was divided. A price with no share by passenger is
  divided by the count of passengers.
- `pkg/cabin` is new. It has the codes of the 4 cabins (F, C, W for
  premium economy, and Y), their order from the front, and
  `cabin.Table`: a carrier's table of booking classes by cabin.
  `cabin.Standard` is the table of a carrier that files none, and
  `Table.With` makes a carrier's own. `cabin.Seats` is the cabin that
  seats a passenger on an aircraft that has not the booked cabin: the
  nearest cabin behind it, and then the nearest in front. `cabin.Others`
  is the order in which an airport tries the other cabins for a
  passenger whose own has no seat.
- `pkg/dcs`: a seat map, a configuration and a load message have premium
  economy between business and the main cabin. `CabinLayout.Classes` is
  the carrier's table of classes.
- `pkg/dcs`: a passenger who waits for a seat when check-in closes takes
  a seat of the nearest cabin in front, and of a cabin behind only when
  none in front has one. Before, the other cabins were tried from the
  front of the aircraft: a passenger of the main cabin was tried in
  first before business. `Station.OtherCabins` gives a carrier another
  order.
- `pkg/dcs`: the record of a passenger keeps the booked cabin when the
  passenger sits in another: `UpgradedFrom` or the new `DowngradedFrom`,
  with the cause in `Moved`. `Station.UpgradeFor` is `Upgrade` with a
  cause. `Passenger.Booked` is the booked cabin. `Tally` has `Up` and
  `Down`.
- `pkg/dcs`: `ChangeEquipment` seats a passenger of a cabin that the new
  aircraft has not in the nearest cabin behind it, and records the move.
  Before, the record kept the old cabin's code when the seat was in
  another cabin.
- `pkg/inventory`: `Inventory.Classes` is the carrier's table of classes,
  and `CompartmentIn` is `CompartmentFor` by a table. A departure lists
  its cabins from the front with premium economy.
- `docs/protocols.md` has the pages that were read, under "Cabins", and
  what is not built.

## v0.1.134 — A solver for a carrier's disrupted day: the aircraft, the crews and the passengers in 1 plan
- `pkg/recovery` is new. `recovery.Solve` takes the state of 1 carrier's
  day as a `Problem`: the flights that have not landed, the aircraft with
  where each is and what it may not fly, the crews with their duties so
  far, the passengers as parties with their whole trips, what each airport
  cannot take, and the costs. It gives a `Plan` for the rest of the day.
  The package has no data of an airline and needs no solver of linear
  programs: it uses the standard library and `pkg/crew`.
- The plan is made of the moves of an operations desk: a flight that
  waits, a cancelled flight, 2 aircraft that take each other's flights
  (also of 2 types, with the passengers that a smaller cabin leaves), a
  ferry, a spare, a flight that another crew takes, a reserve, a crew
  that rides a flight, and each party on the flights that are left. Each
  move has its cost, the amount that its step saved, what the step
  changed, and the passengers of its flight with those who connect.
- The method is a local search with a look-ahead of 2 moves over an exact
  simulation of the day. A limit of time gives the best plan that was
  found. `Plan.Bound` is a cost that no plan can be under, and
  `Plan.Before` is the day with no move. `recovery.Evaluate` counts a day
  and solves nothing.
- A caller gives the legality of a crew as a function. `recovery.Limits`
  makes one from 3 numbers, and `recovery.Rules` from the tables of
  `pkg/crew`, with 14 CFR Part 117 as shipped there. `Problem.FixedCrews`
  is for a carrier whose desk moves no crew.
- The tests hold the solver against days worked by hand, against every
  plan of small days, and against a published example of 3 aircraft and 12
  flights. `docs/protocols.md` has the method, what it does not consider,
  the figures against every plan, the time by the size of the carrier,
  each page that was read, and what is not built.
## v0.1.133 — The loadsheet does not weigh a bag that the hold did not report
- `pkg/dcs` weighed each checked bag of a boarded passenger at the close
  of a flight, also a bag that the same closure listed as not loaded
  (`Reconciliation.NotLoaded`). The loadsheet, the load message and the
  counts then had a bag that was not on the aircraft. Found by wholesky:
  a flight that left bags behind for weight had them on its loadsheet.
- `CloseOptions.HoldReported` is new. With it the caller says that the
  report of the hold is complete: the sortation system reported each bag
  that was loaded, and the station has each report
  (`Station.ApplyBagReport`). A boarded passenger's bag with no report is
  then marked `Bag.Short`. It is not in the load (`AircraftType.Plan`),
  not in the LDM and the loadsheet, and not in `Flight.Counts`.
- Without the option a close is as before, also when a part of the report
  has come. The load weighs each checked bag of a boarded passenger: a
  load that is too heavy on paper is the safe mistake, and a report that
  is not complete must not make the aircraft lighter on paper than it is.

## v0.1.132 — The fuel plan of a flight under a set of rules, and item 19 of the flight plan
- `pkg/dispatch` is new. `dispatch.Build` works out the fuel that a flight
  must carry, part by part: taxi, trip, contingency, alternate, final
  reserve, additional, extra, discretionary, and fuel for a later leg. The
  inputs are the time or the distance of the route with the wind as a
  component, the alternates, the taxi time and the rules. The package has
  no aircraft data: the burn in the cruise and in a hold, the burn of the
  taxi, the speed and the weights are inputs, and a leg can give its fuel
  from the carrier's own figures.
- A plan gives the weights of the flight against the limits that the
  caller gives: zero fuel, take-off, landing, and the fuel that the tanks
  hold. It gives the payload and the fuel that the flight can still take,
  the endurance, and the minutes that the flight can hold at its
  destination before it must leave for its alternate.
- A plan says whether the rules require a destination alternate, with a
  forecast and the minima of the destination that the caller gives.
- 4 sets of rules are shipped, each a `Rules` value: `Domestic` (14 CFR
  121.639), `Flag` (121.645), `FlagPropeller` (121.641) and `EASA` (the
  basic fuel scheme of point CAT.OP.MPA.181 of Regulation (EU) No
  965/2012). Their alternate rules are 14 CFR 121.619 and 121.621 and
  point CAT.OP.MPA.180(b). Another regime is a `Rules` value that the
  caller writes. `docs/protocols.md` names each page that was read, and
  what is not built.
- A heavier flight burns more when the caller gives the cost of weight
  (`Performance.Carry` and `Performance.Weight`). `dispatch.Tanker` is the
  money of fuel that a flight carries for a later leg.
- `pkg/ats` has item 19 of the flight plan (`Message.Supplementary`) and
  the supplementary flight plan message (`TypeSPL`). `ats.Endurance` is the
  element E/ for a total fuel endurance. `Plan.File` puts the alternates of
  a plan in field 16 and its endurance in item 19. The forms are from
  EUROCONTROL's IFPS Users Manual. The manual does not show what divides
  item 18 from item 19 in a filed plan: the package writes item 19 as a
  field of its own, and reads both forms.
- The tests have the figures of each rule worked by hand. 139 mutants of
  the 2 packages were run. 11 lived at first, and each has a test now.

## v0.1.131 — The deferred defects of a fleet under a minimum equipment list
- An operator had no place in jetway for a defect that it deferred. `pkg/mel`
  is the deferred defects of a fleet: `Item` is 1 item of the operator's
  minimum equipment list, with its number in the ATA numbering, its repair
  category and the limits that it puts on the aircraft. `Defer` makes the
  deferral of a defect, and `Log` keeps the deferrals of a fleet.
- A deferral has the time at which its repair interval ends: 3 consecutive
  calendar days for category B, 10 for C and 120 for D. The day on which
  the defect was recorded is not counted, and the days are days of the zone
  of that time. Category A has the interval of the item's remarks, in
  calendar days, flight days, flights or flight hours. `Deferral.Extend`
  extends an interval of category B, C or D once.
- The limits of an item are data that the operator supplies: the lowest
  runway visual range in which the aircraft may land, the longest time from
  an adequate airport, the longest flight, the highest flight level, and
  the things that the aircraft cannot do by the operator's own names. The
  package has no equipment list.
- `Log.CanFly` says whether an aircraft can fly a leg, with a reason for
  each open deferral that is over its interval when the leg leaves and for
  each limit that is against what the leg needs. `Log.DueBy` gives the open
  deferrals that come due by a time, the first first. `Log.Limits` is the
  limits of an aircraft with its open deferrals together.
- The dates in the tests are those of the example in the FAA's Policy
  Letter 25: a defect that is recorded at 10 a.m. on 26 January has a
  3-day interval that ends at midnight the 29th, and a 10-day interval that
  ends at midnight the 5th of February. `docs/protocols.md` has each rule
  with the page that it was read on, and what was not read.

## v0.1.130 — A schedule change has its status in an agent's booking, and the agent accepts it
- A distribution system that heard of a cancelled flight put the booking on
  a queue and left the segment as it was. `Gateway.ScheduleStatus` makes a
  schedule message change the status: a confirmed segment of a cancelled
  flight becomes `UN`, and a `UN` segment of a flight that is put back
  becomes `TK`. A passenger whose segment is `UN` is told that the flight
  flies again. Unset, nothing changes. The practice is that the airline's
  own system sends each booking its status in a teletype message. That
  message was not read, so the status here comes from the schedule message.
- `Gateway.AcceptSchedule` is an agent's acceptance of the schedule changes
  of a record. `TK` becomes `HK`, `TL` becomes `HL`, and a segment that does
  not operate comes off the record. It works the pending tasks of the
  schedule-change queue for those segments. It sends no message to the
  carrier. `rescode.Accepted` has the table, which is Travelport's.
- `Gateway.AdviseSchedule` marks the flights that a passenger holds in
  place of one that does not operate: `HK` becomes `TK`, and the record has
  the task `schedule_moved` on the queue for the agent.
- `irops.Engine.Advise` says a record's booking is an agent's to accept.
  The flights that the engine then holds for the passenger are `TK` until
  the agent accepts them.
- `rescode` has `TN`, a reply with new times to a request. `ReplyTo` gives
  `HN` for it.
- `docs/protocols.md` has the pages that were read: 4 of Travelport's help
  and 2 of Delta's for agencies. An airline can ask an agency for an
  element of its own when a customer accepts, and none is built.
## v0.1.129 — A passenger who does not come loses the later flights of the booking
- A record stayed as it was when a flight left without its passenger: each
  coupon was open, and the passenger held the seats of the later flights.
  `Gateway.NoShow` is the process of a carrier's reservation system for 1
  record and 1 flight, after the carrier's departure control says who did
  not come.
- The coupon of the flight is suspended (`S`) for each passenger who did
  not come. With `NoShowOptions.Refund` it is refunded (`R`) and the
  document is dated as `Refund` dates it: the caller says that the fare has
  a refund, because a record does not keep the rule of its fare.
- When no passenger of the record came, each later segment of the record
  is cancelled, and the coupons of the named documents for those segments
  get the same status. A seat of the node's own carrier goes back to its
  inventory. A carrier that flies a later segment is sent the
  cancellation, as `Cancel` sends it, and a carrier that cannot be told is
  a divergence on the queue. `NoShowOptions.Keep` leaves the later
  segments, and `NoShowOptions.Departed` leaves a segment whose flight has
  left.
- A record whose party came in part is not divided: its later segments
  stand for the whole party. A document that another party issued is not
  changed. A final coupon is not suspended, and a refund takes an open
  coupon and no other.
- The record is written once, with 1 event for the passengers and 1 for
  each cancelled segment. The write is made again on the newer record when
  another writer changed the record first.
- The rule is from 2 pages. The Canadian Transportation Agency quotes a
  carrier's tariff in its Decision No. 136-C-A-2021: a carrier cancels the
  other reservations for continuing or return space of a passenger who
  fails to occupy reserved space. Delta's page for agents on its no-show
  policy gives the status of the unused coupons. `docs/protocols.md` has
  both.
- A carrier that sells a flight under its own number and does not fly it
  holds the passenger's segment under that number. It asks the carrier that
  flies for the same flight under that carrier's number, and that carrier
  has a record of its own. A ticket for the booking was at the carrier that
  sold it and nowhere else: the carrier that flew the passenger had no
  ticket, changed no coupon and billed nothing. `pnr.Segment.LegOf` now
  says that a segment is the operating leg of another, and
  `BookingSegment.LegOf` gives it to `AddSegment`.
- A document that covers a segment is passed on to the carrier of its
  operating leg, as a coupon for the leg: a ticket control request on an
  EDIFACT link, and an SSR TKNE with that carrier's own flight number on a
  teletype link. It goes when the node issues the document, when another
  party advises the node of it, and when the carrier that flies answers
  for a leg that the record had documents for. The party that advised a
  document is not told of it. A leg has no coupon of its own: the coupon of
  the segment that was sold covers it.
- The carrier of an operating leg may change the coupon of the segment
  that was sold. A ticket control request that changes a coupon of a
  document that another party advised is passed on to that party. The word
  of a codeshare coupon then goes from the carrier that flies to the
  carrier that sold, and from there to the system that issued the document.
  A request that came down a network's link goes on down that link.
- The ticket number in the booking message to the carrier that flies is
  common practice as this project knows it. No public page with the rule
  could be opened: `docs/protocols.md` says what was read.
- A node counts the ticket control requests that it sent and that have no
  response yet, by the party: `Gateway.TicketControlAwaited`. A caller that
  is about to take records away waits for the count, and
  `Gateway.ForgetTicketControl` gives up on a party that does not answer.
  wholesky took a day's books away while a carrier was recording such a
  request. The carrier's gateway logged "could not record a coupon status
  change", and the document kept the status before.
- The memory store keeps an event in 96 bytes and the text of its detail.
  It kept the `Event` itself, in a slice that `append` had grown. wholesky
  took a heap profile of a day of 4 carriers whose departure control
  writes each step of a coupon: an event of a coupon was 342 bytes, 210 in
  the slice, 97 of its detail and 36 of the 26 characters of its id. The
  store now keeps the id as its 16 bytes, and does not keep the record's
  key and the sequence number with each event. A payload, the id of a
  message and an id that is no ULID are in a second part that most events
  do not have. The slice of a record is as long as its events. `Events`
  gives each field as before. The timetable of that day added 126 MB of
  events and adds 74 MB. `ulid.NewBytes`, `ulid.Encode` and `ulid.Parse`
  are the 16 bytes of a ULID.
- A record and its events are written to Postgres in 1 statement.
  `UpdatePNR` was a transaction of 4 statements and 1 more for each event,
  and each was a round trip. wholesky flew a day of 1 carrier with its
  books in Postgres 14: the 99,425 writes of its coupons, with the read of
  each record, were 596,466 statements and are 198,851. The events of a
  new record and of a divided record are 1 statement, whatever their
  number. On 1 machine the gain in time is small: the database's own work
  to write the record again is 0.5 ms. A record that another writer takes
  away while the statement waits for its row is a conflict, where it was
  not found. The caller reads the record again, and that read does not
  find it.
- 2 passengers of a name item can have 1 name. Departure control gave
  each element that named the name to the first of them. The second had no
  ticket number, and the first had the number of the second. The first
  element of a kind that names a name is now the first passenger's, the
  second is the second's, and an element past the last of them is the last
  one's. It holds for a ticket number, a service request and a frequent
  flyer number, in a name list and in a changed item. wholesky counted 447
  of 190,583 passengers on board with no ticket number at the airport.
## v0.1.128 — The advisories of the FAA's command centre are read and written
- jetway had the slot messages of the European Network Manager (`pkg/atfm`)
  and nothing of the United States. The Air Traffic Control System Command
  Center of the FAA publishes each traffic management initiative as an
  advisory in text. `pkg/tfm` reads and writes those advisories.
- `tfm.Parse` reads an advisory and `tfm.Build` writes one. A ground delay
  program and an airspace flow program are a `Program`: the element, the
  time of the demand list, the delay assignment mode, the arrivals or
  entries that it takes, the program rate for each hour, the scope, the
  exempt facilities, the airports of Canada, the longest and the mean
  delay, the impacting condition and the comment. A proposed program has
  the time by which users answer. A ground stop is a `Stop`, with its
  period, its scope, the delays before and after, and the probability of
  extension. The cancellation of each is a `Cancel`.
- A scope is the centres whose departures are taken, with the word that
  the advisory has for them (`ALL+CZY_AP`, `2ndTier`, `Manual`), or a
  distance in nautical miles.
- A route advisory is a `Route`: required, recommended, planned or for
  information. It has the traffic that the route is for, the facilities,
  the times for which it is valid, and the routes. The routes are read in
  the 2 forms that the database has: each route on its own line, and the
  origin segments and the destination segments in 2 parts.
- An advisory of another kind is kept as its lines.
- `tfm.ParseMIT` reads a miles-in-trail restriction of the page of current
  restrictions, and `MilesInTrail.String` writes one.
- The tests read 14 advisories of 23 December 2026 and 9 July 2026, and 7
  rows of the page of restrictions of 25 December 2026, as the FAA's pages
  showed them. Each advisory is written back with the same words on the
  same lines.
- FAA Order JO 7210.3 lists the items of an advisory and does not give the
  layout of the text. The layout is that of the advisories that were
  read. The messages by which a carrier substitutes its flights between
  the slots of a program are in files of the FAA's collaborative decision
  making programme. No public page has their form, and they are not built.
- The gateway hands an advisory that comes over the aeronautical fixed
  network to a Ground that implements `gateway.AdvisoryReceiver`, with its
  envelope, as it hands a slot message to an `ATFMReceiver`. The message
  has the kind `TFM/GDP/MSP`. `GroundFuncs` has `OnAdvisory`. A node with
  no such Ground files the advisory.
## v0.1.127 — A fare has a brand, a record can be a group's, and a frequent flyer number travels
- A carrier sells 1 cabin as several products, and a fare had a class and
  no product. `fare.Brand` is a brand: a code, a name, a tier, a free
  baggage allowance and features, each `included`, `chargeable` or `not
  offered`. `fare.Fare.Brand` names the brand that a fare is a fare of. A
  tariff that has brands implements `fare.Brander`, and `fare.Filing` has
  them under `brands`.
- Pricing follows the brand. `fare.Segment.Brand` is the brand that a
  segment is booked in, and only a fare of that brand pays for it. With no
  brand the cheapest fare of the class pays. The lowest fare search stays
  in the brand that is asked for. A class with a fare and none of the brand
  is refused as `brand not filed in the class`.
- The record keeps the brand: `pnr.Segment.Brand`, `pnr.FareComponent.Brand`
  and, on a ticket, `pnr.Coupon.Baggage` with the brand's allowance. A
  booking request names the brand of each segment. The gateway prices the
  booking in it and refuses a seller's quote of another brand.
- An NDC order carries the brand as a price class. `OrderCreateRQ` is read
  with its `PriceClassList` and each item's `PriceClassRef`.
  `ndc.BuildOrderViewWith` writes a fare component with the reference for
  each segment that has a brand, and lists each price class 1 time. The
  structure is that of the 17.2 schema as Iberia's public documentation
  gives it.
- A passenger who is moved keeps the brand. `gateway.AddSegment` puts the
  brand of the request on the new segment. `pkg/irops` asks for a new
  flight in the brand of the cancelled segment when the same carrier sells
  it. A flight that another carrier sells has no brand.
- `docs/protocols.md` has the pages that were read. ATPCO's record layouts
  and its letters for a feature were not read.
- A record can be a group's. `pnr.Group` is the group's name and the
  seats that it holds, and `PNR.Unnamed` is the seats with no name yet. A
  booking request with `group` needs no passenger: it holds the group's
  seats on the node's own flights and carries the service request `GRPS`.
  `Gateway.NameGroup` adds names, up to the seats with no name.
  `Gateway.ReduceGroup` gives seats with no name back: the record, its
  segments and `GRPS` lose them, and the node's inventory sells them
  again. It refuses to leave fewer than 10 seats.
- A name of a name list has its party or group identification:
  `2DOE/JACKMR/JANEMS-C3` is `pnl.Name.Group` `C` and `GroupSeats` 3, and
  the name is no longer read with the identification in it.
  `pnl.Name.GroupName` is the `.C/` element. The airport keeps the group
  of each passenger in `dcs.Passenger.Group`.
- PNRGOV carries a group that has no names as `TIF+NAME:G`, and reads it
  back as a group with the seats of its flights. Such a record was left
  out of a push before.
- Not built: a group on another carrier's flight. The element that
  carries a group's name in an AIRIMP message was not read.
- A frequent flyer number is read, kept and passed on. `pnr.FrequentFlyer`
  is a member's number in an airline's programme, and
  `pnr.ParseFrequentFlyer` reads each form that a public page shows. A
  booking request gives a passenger's number: the record keeps it and
  has an SSR `FQTV` for each carrier of the itinerary.
- A reservation message carries `FQTV`, `FQTR`, `FQTU` and `FQTS` with the
  number after a slash and the passenger after a hyphen, as it carries a
  contact request: `SSR FQTV DL HK1/DL0123456789-1SMITH/ROBERTMR`. A
  number that arrives in a message is put on its passenger. Before this
  version the passenger's name was a part of the request's text.
- A name list carries the number as `.R/FQTV AI 43211`, and the airport
  reads it with the passenger that it names, and the `.F/` element too.
  `dcs.Passenger.FrequentFlyer` is the number at the airport.
- `dcs.Station.Priority` ranks the passengers who wait for a seat with a
  claim to one: the higher rank is seated first, and of 2 with 1 rank the
  one who has waited longer. `dcs.Station.Upgrade` moves an accepted
  passenger into a free seat of another cabin, gives back the seat that
  the passenger had, and keeps the cabin that was booked.
- PNRGOV writes a number that a record keeps with no colon as the airline
  and the number in `FTI`. It wrote such a number as 1 component.
- Not built: a member's tier on the wire. The form of a tier in the text
  of `FQTV` or `FQTS`, in `FTI` and in a baggage message was not read.

## v0.1.126 — A carrier's own departure control changes the coupons of its tickets
- A coupon was open from the sale until another carrier's ticket control
  message changed it. A node that is a carrier's own reservation system had
  no path from the carrier's own departure control to the coupons of the
  carrier's own tickets. The coupon of a flown leg stayed open, and a refund
  or an exchange took it. v0.1.125 let a refund name its segments, and
  `Exchange` still put the open coupon of a flown leg into the new document.
- `gateway.Gateway.ChangeCoupons` is the path of the node's own departure
  control. It takes a record, a flight as `pkg/dcs` names it, and the ticket
  numbers that departure control has, each with a new status. It writes the
  record once for the passengers of 1 flight, with 1 event, and it reads the
  record again when another writer changed it first, 5 times at the most.
  `AirportCoupons` takes the passengers of a departure, and
  `CouponStatusFor` gives the status of each place in it: accepted is `C`,
  boarded is `L`, boarded on a flight that has left is `F`, and each other
  place is `O`.
- The 2 paths ask 1 rule. `moveCoupon` decides for a ticket control message
  and for the node's own departure control: a carrier changes a coupon of a
  segment that it operates, a status that is not published is not set, and
  a final coupon does not move. A change to the status that a coupon has
  changes nothing and is not refused. This changes 1 answer of the older
  path: a second report that a coupon is flown was refused, and it is now
  accepted with no change.
- The flight says which coupon it is. Departure control has the ticket
  number from its name list, and a reissue after the list makes the number
  old. When the coupon of the document that is named was exchanged, the
  coupon is that of the document that was issued in exchange.
- A document that another party issued has `pnr.Ticket.AdvisedBy`, the
  party that advised it: the party that a ticket control advice names, or
  the carrier that a teletype advice is from. The gateway tells that party
  what became of the coupon at the airport: `A` when departure control takes
  the coupon, the final status, and `O` when the coupon is given back.
  `CouponOptions.Peer` gives the link when the node is behind a switch. A
  party that has no link, or a teletype link, is a divergence on the queue.
- `Exchange` gives the new document a coupon for each live segment that the
  passenger has no standing coupon for. A coupon that is not open stands:
  checked in, lifted, flown or refunded. A passenger who had flown the first
  leg had the flown coupon on the old document and an open coupon for the
  same leg on the new one. A passenger who has an open coupon and no segment
  to reissue it over is not exchanged. `Refund` took an open coupon and no
  other before, and has a test with a flown and a checked-in coupon.
- A ticket control message that comes down a network's link is from the
  sender of its interchange. A node behind a switch refused each change,
  because the network operates no segment, and addressed its answer to
  nobody.
- An advice of a document names its traveller: the `TIF` segment of the
  request has the passenger of the document and no other. The carrier that
  is told records the document against that passenger. It recorded each
  document of a party against the first passenger. It records each coupon
  of an advice against the next segment that it flies, and recorded them
  all against 1 segment.
- The bus has an event of the type `coupon` for each write of
  `ChangeCoupons`, with the documents, the coupons and the statuses. It has
  no `pnr` event for that write: a `pnr` event carries a copy of the record.
  `BenchmarkChangeCoupons` has 1 write of a booking of 2 passengers at 4.4
  microseconds with the store in memory.
- `gateway.CouponOf` gives the coupon that a document has for a flight, as
  `ChangeCoupons` finds it. A display of a departure reads it.
- `store.Mem.FindPNRByDocument` compares the 2 parts of each number. It
  made a string for each ticket of the store at each lookup, and each ticket
  control message is 1 lookup.
- An embedder that does not call `ChangeCoupons` has the coupons as before.
  The statuses of each step and their sources are in docs/protocols.md. IATA
  Resolution 722 was not read. The step at which the issuer hears `A`, the
  door as the step that sets `F`, and a cancelled flight that gives each
  coupon back are common practice as this project knows it.

## v0.1.125 — A passenger's contact is on the record, and the passenger is told of a change
- A cancelled or retimed flight became a task on a queue, and nobody told
  the passenger. The record had no contact for operations either: a line
  `SSR CTCE BA HK1/J.SMITH//EXAMPLE.COM` matched no recognizer and stayed
  on the record as an unparsed fragment.
- `pkg/pnr` has the passenger's contact: `SSR CTCE` (an e-mail address),
  `SSR CTCM` (a mobile phone number) and `SSR CTCR` (the passenger refused
  to give one). `EncodeContactEmail` writes an address with the 3
  substitutes that agents use for the element: `//` for `@`, `..` for `_`
  and `./` for `-`. It refuses an address that does not read back as it
  was written: `a._b` and `a_.b` are both written `A...B`. `ContactFor`
  gives 1 passenger's contact: the requests that name the passenger, and
  then the booking's. The rule was read on one public page, Delta's agency
  policy on the SSRCTCE/M/R fields. IATA Resolution 830d and AIRIMP were
  not read.
- `pkg/airimp` reads a service request whose text follows the status
  after a slash, as the published entries have it, for each code. It
  reads the passenger of a contact request from a name association after
  a dash, and `Apply` files the contact against that passenger. `BuildSell`
  passes each contact on to the carrier that it is for, and a contact for
  `YY` to each carrier. A contact that makes a line of more than 63
  characters is not passed on: the rule of AIRIMP for such an element
  was not read.
- `pkg/padis` carries the passenger of a contact request in a second
  element of the `SSR` segment, as the PNRGOV guide does, and reads it
  against the traveller references of the `TIF` segments.
- A booking request takes `email`, `mobile`, `language` and
  `contact_refused` for each passenger. `CTCE` and `CTCM` are marked as
  personal data wherever a request is read, as `DOCS` is.
- `pkg/notify` is new. A `Notifier` takes a record and an event on 1 of
  its segments: cancelled, retimed, moved to other flights, or put back.
  It makes 1 notice for each contact of the record, as a text message or
  an e-mail, with the facts as data and as a plain text. The notice names
  the passengers whom it is for: a booking of 4 with 1 address has 1
  notice for the 4, and a passenger with a contact of their own has their
  own. It hands each notice to a `Sink`: `LogSink` writes a line with the
  contact hidden, and `HTTPSink` posts JSON to a URL. It sends nothing
  itself. A passenger is told a thing once: a notice does not name a
  passenger to whom the event says nothing new. The passengers who could
  not be reached are recorded with the reason: no contact, refused, or
  not delivered.
- `gateway.Gateway.Notify` tells the passengers of each booking that an
  `ASM` or `SSM` with `CNL`, `TIM` or `RIN` touches. `irops.Engine.Notify`
  tells a passenger of the flights that the engine moved them to, and
  `Reaccommodate` tells the passengers of a booking that it could not
  move of the cancellation. Both are optional. A gateway or an engine
  with none is as it was. `notify:` in the configuration gives `jetwayd`
  a notifier with the log sink or the HTTP sink.
- `gateway.RefundOptions.Segments` names the segments whose coupons a
  refund is of. `Refund` refunded each open coupon of a record, and a
  coupon is open until a message lifts it. So the refund of 1 cancelled
  leg also refunded the coupon of a leg that the passenger had flown,
  where no departure control lifted it, and the coupon of a leg that the
  passenger kept. A refund that names no segment is as it was, and the
  HTTP route names none.
- The fuzzing of the address decoder found that `0//@` read as the
  address `0@@`. A text with an `@` in it is now no address.

## v0.1.124 — The connection that came last has a peer's link
- A peer has 1 link on a TCP listener, and a connection that comes later
  takes it. The listener identified each connection on a goroutine of its
  own, after the handshake or the hello, and the connection that was
  identified last took the link. An older connection could be identified
  after a newer one, and it then closed the newer one. A connection that
  was opened and closed with nothing said, from a peer that the listener
  knows by its network, could end the link that the peer was using. The
  CI run of v0.1.123 failed that way: a test opens a connection to see
  that the listener is up, closes it, and opens its link, and the first
  connection closed the second. The link now goes to the connection that
  the listener accepted last. An older connection that is identified
  after a newer one is closed, and
  `jetway_ingress_rejected_total` counts it with the reason
  `older_connection`.

## v0.1.123 — A result of departure control has passengers of its own
- Departure control gave its callers its own records of the passengers.
  `Accept`, `AcceptGoShow`, `CloseCheckIn`, `CloseFlight`, `CancelFlight`
  and `ChangeEquipment` returned pointers into the station. `Board`,
  `Offload`, `Waiting` and `Volunteer` returned a copy that shared the
  passenger's bags, times and connections with the station. A caller
  reads a result with no lock. On wholesky, a carrier read an acceptance
  for its bag message while another worker cancelled the same flight, and
  the race detector found the read and the write in 3 runs of 112. The
  acceptance then had a passenger who was offloaded, with the bag pulled.
  Each result now has a copy of each passenger that shares nothing with
  the station. A result is the passenger as the operation left them, and
  a caller that writes to a result does not write to the station.
- A test fills each part of a passenger by reflection and fails for a
  slice or a pointer that a copy shares, so a part that is added later is
  covered. A second test goes through each operation and holds each
  passenger of each result against the station's record.

## v0.1.122 — A copy of a record shares nothing with the store
- The in-memory store gave out copies of a record that shared what their
  parts point to: the coupons of each ticket, the pricing, a ticketing
  deadline, a passenger's frequent flyer numbers. The gateway sets a
  coupon's status on its copy and then writes the record. The status was
  in the stored record before the write, with no new version and no
  event, and it stayed there when the store refused the write for a
  version conflict. A copy now has each part of its own. A test fills
  each part of a record by reflection and fails for a slice or a pointer
  that a copy shares with the store, so a part that is added later is
  covered. The Postgres store never shared memory.
- An advised ticket and a coupon status change were not tried again
  after a version conflict. On wholesky's recorded US day, with 5
  carriers, a ticket advice to American met another writer on the same
  booking. The advice went to the dead letter queue, and the operating
  carrier flew a passenger whose ticket it did not have. A coupon change
  that met a conflict was refused to the carrier that reported it. The
  gateway now reads the record again and writes on the newer state, 5
  times at the most, as it does for a booking message. A second copy of
  an advice that another writer recorded first is not recorded twice.
- A coupon change that could not be recorded was answered with the
  coupon at its new status beside the refusal. The answer now names no
  coupon.

## v0.1.121 — The network programme takes the steps of the legs that move
- `inventory.DualPrices` cost a large network more than its share. On
  wholesky's recorded US day, a carrier of 2,330 legs and 53,000
  products was priced at its 16 data collection points in 1.07 seconds,
  and a carrier of 4,222 legs and 118,000 products in 6.7 seconds. Each
  pass of the descent took a step of every leg that was short of seats,
  and each step sorted the leg's products. Most passes moved 2 to 8
  legs. 2 legs that share a trip whose products are near in value move
  each other by the difference of 2 values in each pass, for 100 passes
  or more. One point of the larger carrier took 790,650 steps for the
  4,977 that moved a price.
- A leg now takes its step when a price that the step reads has moved
  since its last step: its own, or that of a leg that shares a product
  with it. A move between 2 legs is tried again when a price that it
  reads has moved. On the dual as it is, a step that is not taken would
  have moved nothing, and the prices are the same to the last bit. On
  the smoothed dual a leg takes its step when the prices beside it have
  moved by a hundredth of the width in all, and the value of the dual
  is within 1 part in 100,000 of the descent that steps every leg. The
  sorts are no longer by reflection. The same 2 carriers take 0.19 and
  0.63 seconds, and the point that took 790,650 steps takes 22,556.
  The time now follows the legs that are short of seats: 1,106 of the
  smaller carrier's and 3,797 of the larger's.
- `inventory.DualNetwork` is a network that is priced many times. At
  each data collection point `DualPricesFrom` sorted the names of the
  legs and looked up each leg of each product by its name: 87 ms of the
  larger carrier's day. `NewDualNetwork` reads the names once, and
  `Prices` takes the capacity, the fares, the demand and the start by
  index. `DualPricesFrom` is made from it and gives the answers that it
  gave.
- `TestDualPricesFromTheStepBefore` drew a number for each leg in the
  order of a map, so its networks were not the same from run to run: 6
  runs had a worst step from 1 part in 372 to 1 part in 916 over the
  simplex's optimum. It now draws in the order of the legs' names, and
  the worst step is 1 part in 665, before this change and after it.
- `BenchmarkDualNetworkOverACarriersDay` prices 2 networks in the shape
  of those 2 carriers at 16 points each. They take 0.13 and 0.43
  seconds. With a step of every leg in each pass they took 0.55 and
  4.39 seconds.

## v0.1.120 — A forecast that an analyst may change, and a network programme for a whole schedule
- `inventory.History` read a product that few shoppers look at as having
  several times its demand. A caller that counts exposure in the
  shoppers who looked reports nothing for a time frame in which nobody
  looked, and the record took such a frame as not observed. The
  forecast was then of the departures in which somebody looked.
  wholesky's records of trips over 2 flights forecast 2.4 times what
  they booked, against 1.08 for its records of flights. `History` has
  `Complete`: a caller sets it to say that each departure's log is of
  the whole booking window, and a frame with nothing exposed then counts
  as a frame with no demand. Without it the reading is as before.
- `inventory.Influence` is an analyst's change to what a record
  forecasts, for one question: another reading of the record, or the
  demand of a class in a time frame multiplied. `ControlsUnder` and
  `ToComeUnder` take one, and the record is not changed. `ByFrame` is
  the forecast frame by frame, for a caller that reads every frame of
  many records. A record now keeps what it says by the method it was
  read with, so 2 readings do not undo each other.
- `inventory.Protection` is the demand still to come in order of what it
  is worth. `For` gives the seats that EMSRb holds back from a request
  of any value, where `Controls` gives them for the values of the
  cabin's own classes. A passenger who connects has a value on a leg
  that is not a class's: `NetworkValue` is the fare less the
  displacement cost of the other legs, and `VirtualClass` is the value
  class that a value falls in. The tests hold both against the slides
  of Belobaba's lecture on origin-destination control (MIT
  OpenCourseWare 16.75J, lecture 20, 2006): the 15 fares of its Nice to
  Frankfurt leg in their 10 virtual classes, and the 12 answers of its
  bid price example.
- `inventory.DualPrices` prices the legs of a network that is too large
  for the simplex of `NetworkBidPrices`: a carrier's whole day, at each
  data collection point of its booking window. It descends on the dual
  of the same deterministic programme, one leg's price at a time, and
  `DualPricesFrom` starts from the prices of the step before. The
  method is this package's own. Its tests hold it against the simplex:
  within 1 part in 2,000 over 150 networks, within 1 part in 200 when a
  network is priced 16 times in sequence, and exact on the examples
  worked by hand. 950 legs and 13,700 products take 69 ms, and 2.5 ms from
  the prices of the step before.

## v0.1.119 — An airline moves the passengers of a flight that it cancels
- `pkg/irops` moved a booking at a distribution system only, and only to
  another flight over the same city pair. An airline that cancels a
  flight sends the schedule message and receives none, so the bookings
  in its own book stayed on the cancelled flight. `Engine.Reaccommodate`
  is the airline's side. It queues each booking that the system holds on
  a flight and works it at once. `Moves` leaves a booking to the system
  that holds it, and `Before` gives the order of the passengers. A
  booking that nothing can carry stays on the queue, and a second call
  tries it again.
- An engine with a `Router` moves a booking over a routing of 1 leg or
  more, for the rest of the trip. A leg that connected off the cancelled
  leg is replaced, or is kept when the routing names it again. A routing
  is held whole: when 1 leg is refused, the engine gives back the legs
  that it took. A routing that does not reach the end of the trip is not
  used. The seams are `Candidate.Class`, `ClassOrder`, `Departed`, `Now`,
  `MaxConnect` and `OnAsked`. The outcome has the kind of the routing and
  the segments held and dropped. The tests work 5 cases by hand. No
  standard sets how a reaccommodation function works, and the package
  says which parts are an airline's practice.
- A leg that `Gateway.AddSegment` added to a booking was requested with
  the sender's locator and not the carrier's. The carrier opened a second
  record for the leg and answered with that record's locator. The
  cancellation of the old leg then named the second record, the carrier
  logged an unknown segment, and the seat stayed sold. In wholesky a
  passenger whom a distribution system moved off a cancelled flight
  stayed counted on that flight at the airline. `airimp.BuildSell` and
  `padis.BuildPAOREQ` now carry the carrier's locator when the booking
  has one, as the 2 cancellation builders did.
- `padis.BuildPAORES` answered every segment of the carrier's record,
  with NO for each segment that nobody had decided. The response to a
  request for 1 added leg then refused the legs that the passenger held.
  It now answers a segment that was decided or that waits for an answer.
  The Type B reply answered the segments of the request and had no such
  fault.

## v0.1.118 — A part does not begin with a folded line
- A departure control list that ran to several parts could end a part
  between a name item and the line that it folds onto. The next part
  then began with the fold, and the parser, which reads a fold since
  v0.1.117, had no name to add it to. wholesky's switch sent 132 such
  parts to the dead letter queue in a morning. The paginator now ends a
  part between 2 items.

## v0.1.117 — A bag office's file is filed, and a folded name is read back
- The gateway sent each baggage tracing file (AHL, OHD, FWD) to the dead
  letter queue. `pkg/baggage` has the codec, and the gateway did not ask
  it: the file went to the reservation grammar, which refused it for
  naming no record. wholesky's carriers wrote 11,900 such lines to the
  log in the evening bank of 1 day. The gateway now classifies a tracing
  file and files it. A `Ground` that implements `TracingReceiver` is
  handed it, and `GroundFuncs` has `OnTracing`. The console explains it.
- `dcs.ParseETL` and `dcs.ParsePFS` refused a part that `BuildETL` and
  `BuildPFS` had written. A name item longer than a Type B line is
  folded, and the 2 parsers read the folded line as a name. wholesky's
  switch sent 25 ticket lists to the dead letter queue for it. They now
  read the fold, with `pnl.IsContinuation` and `pnl.Continue`. A test
  reads the part that the switch refused.

## v0.1.116 — OpenTelemetry 1.47
- OpenTelemetry is at 1.47.0, from 1.46.0. Versions before it do not
  hold an attribute value to `AttributeValueLengthLimit` when the value
  is made of the replacement character (GHSA advisories on
  `go.opentelemetry.io/otel/sdk` and `go.opentelemetry.io/otel/trace`).
  The gateway sets its own span attributes, and tracing is off unless
  the configuration names a collector.

## v0.1.115 — A console that shows a message as what it is
- The console explained each Type B message with the reservation
  grammar, apart from availability. A movement message or a baggage
  message that the gateway had decoded and applied read "AIRIMP unknown",
  with a warning for each of its lines. The console now uses the codec of
  the message's family, in the order that the gateway tries them:
  schedule, movement, datalink, name list, departure control, baggage. A
  test explains the published example of each family. A message that its
  codec cannot read is shown with the codec's complaint and each line as
  it arrived.
- The booking form listed the 10 flights of the simulated carriers on
  every node. A carrier's node in a wholesky world offered BA0175 from
  LHR to JFK, which that world does not fly. With no simulated carriers
  the form now lists the flights that the node holds availability for,
  and it takes a flight that the operator types.
- `transport.LinkPressure` reads the outbound queues of the process: how
  many links there are, how many frames wait on the fullest, and how
  many sends were refused. A relay cannot slow what it relays. A program
  that makes the traffic can: wholesky at 360 times real time sent more
  than its links carried, and 33,929 messages went to the dead letter
  queue with nothing to tell the simulator to wait.

## v0.1.114 — A message costs the same at any bound
- The in-memory store at its bound on messages copied the id of every
  message it kept at each write, and sorted them all when 2 writers' ids
  arrived out of order. At a bound of 40,000 a message took 0.4 ms with
  the lock held. wholesky's carriers each keep 20,000 messages and send
  some thousands a second: 12,000 senders waited for 1 carrier's log, and
  the simulator's day waited behind them for 4 minutes at each midnight.
- The log now moves along its array, and an id that arrives out of order
  goes to its place a few from the end. 20,000 messages take the same
  time at a bound of 1,000 and at one of 40,000. What is kept is the
  same: the newest by id, in order.

## v0.1.113 — A store whose lock is held for the work asked, and not for the store's size
- The in-memory store read every record to find one flight's records,
  with its lock held. A store of 200,000 records took 45 ms for each
  flight. wholesky asked for 150 flights a minute as they came to their
  name lists: the questions came faster than the answers, 4,000 callers
  waited for the lock, and the simulator's day stood behind them and did
  not begin. The store now keeps, for each flight, the records that have
  a segment on it. A lookup reads those and asks each one what the
  reading of every record asked, so the answers are the same: the
  lookup that took 45 ms takes 3 microseconds. A test holds the index
  to that reading through 3,000 writes, divisions and removals.
- A record that left the store read the whole queue to take its items
  with it, and copied it. 20,000 records with an item each took 3
  seconds to prune, under the lock, and the time grew with the square of
  the number. Each record now has a list of its own items, and the
  queue's order is copied when half of it is items that have left.
  20,000 records now leave in 15 ms. The bound on records had the same
  cost at each write past it.
- `jetwayctl` waited for ever for a node that took a request and did not
  answer. A command now gives up after `JETWAY_TIMEOUT`, which is 30
  seconds when it is not set.
- Not changed: a lookup by document number or by a partner's locator
  still reads every record. Each runs once for a ticketing message and
  not once for a flight.

## v0.1.112 — A lean on the ladder, and a booking record that can be read
- `inventory.Controller.Adjust` is the carrier's own lean on a ladder
  that the optimiser made: a standing instruction of its analysts. It is
  applied to the ladder a cabin sells under and to the one that network
  control reads with its fares.
- The price of a cabin's next seat was the fare of a class that was not
  on sale. `bidPrice` counted a class open by its own limit alone, as
  the inventory did before v0.1.110. It now asks the same question as a
  sale does.
- `History.Curve` gives the record's bookings by time frame and class.
  `History.SetMethod` changes how a record is read: each record holds
  what any of the 3 methods needs.
- `Inventory.LiftAll` takes every hold and every forced status off every
  departure, for a system that sells one date again and again.

## v0.1.111 — A bounded store that does not sort at each write
- The in-memory store sorted the id of every record at each write past
  its bound on records, to discard 1. A store with a bound of 20,000
  that was loaded with 300,000 records sorted 20,001 ids 280,000 times.
  wholesky's fill of 5 large carriers spent 41 % of its processor time
  there and took over 15 minutes. It now takes 11 seconds.
- The oldest record now comes off a heap. The rule is the same: the
  records whose ids sort last are kept. A test works the rule the slow
  way through 3,000 writes, prunes and changes of the bound, and holds
  the store to it.

## v0.1.110 — An analyst's holds, and a class that closes with the class above it
- `pkg/inventory` let a low class sell after the class above it had
  closed. A class was counted against its own authorisation and not
  against the authorisations above it. With a ladder of 174, 100 and 40
  and 90 sold in the middle class and 10 in the low one, the middle class
  was closed and the low one had 30 left. The passenger of the dearer
  fare bought the cheaper one. A class may now take the least of what it
  and each class above it has left.
- An analyst can hold a number over the optimiser. `SetAuthorization`
  holds a class's authorisation on a departure, and `SetCapacity` holds a
  cabin's authorised capacity. A negative number lifts the hold. The
  ladder stays nested around a held class. `CabinLimit` gives a cabin's
  limit with the hold applied, and a `Controller` that takes it as its
  `Authorized` nests its ladder under a held capacity.
- `Departure` gives the cabins of a departure as an analyst reads them:
  the seats, the limit and what the optimiser set, and for each class
  its authorisation, its bookings, what it may still sell, its forced
  status and whether it is held.
- `Lift` takes every hold and every forced status off a departure.
- `api.ConsolePage` serves the console's page. An embedder that keeps
  its own page at the root mounts the console under a prefix with it.
  A test holds the page to relative request paths.

## v0.1.109 — An infant on a lap is nobody's volunteer
- `pkg/dcs` let an infant on a lap give up a seat it did not hold, and
  counted an infant as a volunteer or as a denied boarding when its adult
  was one. A carrier that pays by those counts paid the infant.
- `Station.Volunteer` now answers `ErrLapInfant` for an infant. When an
  adult gives up a seat and no other adult of the party flies, the
  party's infants come off too, in `Volunteered.With`.
- An infant on a lap is in none of the counts of seats. `Tally` leaves
  it out, and so do the waiting, denied and volunteer counts of
  `Counts` and the list `Closure.Denied`. The alerts count the
  passengers who need seats. The accepted and boarded counts and the
  load still have the infant.

## v0.1.108 — An infant on a lap takes no seat
- `pkg/dcs` gave every name of a party a seat at acceptance, an infant
  too. A party of 2 adults and an infant holds 2 seats and took 3, so a
  cabin sold to its last seat had none for its last passenger. That
  passenger waited for a seat, and on a full flight was denied boarding,
  on a flight that was not oversold.
- An infant is now accepted with no seat of its own. A party's infants
  wait with its adults when the cabin is full, and are accepted with the
  first adult who is seated. The load still counts the infant.

## v0.1.107 — A carrier's price list for what it sells beside the seat
- `pkg/ancillary` is new. A `Catalogue` is a carrier's optional services
  and its price list for them: a checked bag, a seat chosen in advance,
  a seat with more legroom, a meal, the internet, a blanket. jetway had
  the document that carries such a sale, the EMD, and nothing that said
  what a service costs a given passenger.
- The rules for a service are tried in the order they are listed, and
  the first rule that matches the passenger decides. A rule can ask for
  a cabin, a booking class, a fare brand, a loyalty tier, a domestic or
  international itinerary, a distance, a flight time, a peak day, the
  moment of sale and which unit this is. Its outcome is a price, or
  "included", or "not offered".
- `Catalogue.Price` gives the price of one unit, `Total` the price of
  several units each at its own unit's price, and `Menu` every service
  that the passenger can buy at a moment. A service with no rule that
  matches is not for sale.
- The package carries no sub codes. A caller's catalogue brings its own,
  and a `Quote` gives the reason for issuance code and the sub code for
  the EMD coupon.

## v0.1.106 — Overbooking, and the passenger who came to a full cabin
- An empty seat at departure is 1 of 3 things, and jetway now keeps
  them apart. A seat that nobody booked is unsold. A seat booked by a
  passenger who did not come is a no-show. A no-show's seat in a cabin
  that had reached its limit is spoiled. A passenger who came and found
  no seat is none of these: that is a denied boarding.
- `inventory.Shows` is a cabin's record of who came: at each departure,
  the confirmed bookings and the passengers who showed up. `Shows.Rate`
  gives the mean show-up rate and its deviation from one departure to
  the next.
- `inventory.Deterministic`, `Probabilistic` and `CostBased` are the 3
  overbooking models of Peter Belobaba's lecture (MIT OpenCourseWare
  16.75J, lecture 19). Each gives a cabin's authorised capacity.
  `Expected` gives the denied boardings and the spoiled seats to expect
  at a limit. The tests hold the models against the lecture's worked
  figures: 125 and 113 bookings for 100 seats, and the 2 charts of the
  cost-based example.
- `Inventory.Authorized` and `Controller.Authorized` take the limit. A
  cabin then sells to its authorised capacity and not to its seats, the
  class ladder is nested under that, and availability counts the
  bookings left. `Pool.Authorized` reports it.
- `pkg/dcs` refused a booked passenger who came to a full cabin, and
  reported the passenger as a no-show when the flight closed. The
  passenger now waits for a seat with a claim to one, ahead of every
  standby, with the bags held. When check-in closes, the passengers who
  wait take the seats of the passengers who did not come, in another
  cabin when their own is full.
- `Station.Volunteer` records that a seated passenger gives up the seat
  for the carrier's offer, and gives the seat to the passenger who has
  waited longest. `POST /api/dcs/flight/{flight}/{date}/volunteer` is
  the agent's call. `Station.Waiting` lists the passengers who wait.
- At the door a seat that an accepted passenger never came to the gate
  for goes to a passenger who waits. A passenger who still has no seat
  is denied boarding. `Closure.Denied` lists them, with the cause:
  an oversold cabin or a smaller aircraft. The law treats the 2
  differently. The PFS reports them under `INVOL`, and a volunteer under
  `OFFLD`.
- `Flight.Tally` counts each cabin of a closed flight as revenue
  management counts it: booked, no-show, offloaded, denied, boarded.
- An aircraft change gave 2 re-seated passengers the same seat, and
  displaced nobody when the smaller cabin was too small. A re-seated
  passenger now takes the seat before the next passenger is seated.

## v0.1.105 — A forecast learned from a flight's own departures
- `pkg/inventory` had the optimiser, EMSR-b, and no forecaster. The
  caller gave the demand by class. `inventory.History` is now the
  forecaster: the booking record of one flight's cabin over its past
  departures, and the class controls that the record gives.
- The record is kept by time frame and by strategy. A strategy is the
  lowest class on sale. For each one the record holds how long it was in
  force and what was sold in all classes meanwhile. `Log.Expose` and
  `Log.Sale` write a departure, and `History.Record` adds it.
- Bookings are divided by the time on sale. A class that was closed took
  no bookings, and a forecast that reads those sales as demand protects
  fewer seats at each departure. The division is the maximum-likelihood
  rate of a Poisson stream that was observed for part of the time.
- `MarginalRevenue` is the marginal revenue transformation of Fiig,
  Isler, Hopperstad and Belobaba (2010). It turns the demand and revenue
  of each strategy into independent demands at adjusted fares, which
  EMSR-b can take. A traveller who would pay a higher fare buys the lower
  fare when it is on sale, and the adjusted fare of the lower class
  counts that loss. The tests hold `MarginalRevenue` and `EMSRb` against
  tables 1 and 2 of the paper.
- `History.Controls` gives each class's value, the seats to hold back
  from it, and whether to sell it, at the start of a time frame.
  `Authorizations` turns the controls into the nested limits that an
  `Inventory` sells under. `History.ToCome` gives the demand still to
  come by class.
- `History.Method` selects how the record is read, so that the 3 ways can
  be measured against each other: fare adjusted, unconstrained class by
  class, or sales read as demand. A test runs example 5 of Cooper,
  Homem-de-Mello and Kleywegt's spiral-down paper. The manager's own
  model protects 70 seats and the best level is 95, as the paper has
  them. From 70, sales read as demand end at 7 seats protected and a
  revenue of 72. Fare adjustment ends at 94 seats and a revenue of 96.5.
- A strategy that is no longer used is forgotten after about 3 weeks of
  departures, and its class is then tried again at its fare.
  `History.Salt` spreads that over 2 weeks, so the flights of a carrier
  do not all try their closed classes again on one day.

## v0.1.104 — A split store exports its records
- `store.Split` did not implement `store.Exporter`. A caller that asked
  a store for its records one by one found that a hosted carrier's
  store, with its messages in memory and its records in Postgres, could
  not give them. `Split.ExportPNRs` now streams from the records store.

## v0.1.103 — An empty override is taken off
- `SetOverride` with an empty status stored the empty status. The next
  request for the class was answered with no status code. An empty
  status now removes the override, in `pkg/inventory` and in the
  gateway's simple inventory, and the class sells as its ladder says.

## v0.1.102 — An own sale does not write to a published record
- v0.1.100 decided a carrier's own segments on the record that `Book`
  had just published on the bus. A subscriber that read the record at
  that moment raced with the write. The own-sale step now reads its own
  copy from the store, decides on that, and publishes it. `Book` and
  `AddSegment` return the decided copy. A test with a bus listener fails
  under the race detector on the old code.

## v0.1.101 — A class sold past its limit stays closed
- `pkg/inventory` counted the seats a class may still sell as its
  authorisation less what was sold in it and below it. The controller
  sets the authorisations again at every question. When a forecast
  strengthened, a class's authorisation fell under what the class had
  sold, the count went negative, and the callers read a negative count
  as "no ladder". The class then sold to the last seat of the cabin and
  was advertised as open. The count now stops at zero. wholesky found
  it: a carrier's lowest class had closed, a sale in the class above
  moved the limit down by 2, and the next request was confirmed.

## v0.1.100 — A carrier's node sells its own seats
- A node with a carrier's identity and a `Responder` could answer other
  systems' requests and could not sell for itself. A booking of its own
  flight made on the node, from its console, its API or an NDC order,
  wrote the record, found no link to itself, and left the segment at
  `HN` for ever. The node now decides its own carrier's segments from
  its own inventory when the booking is made, with a nil peer and no
  message. `Gateway.Own` reports whether a carrier's seats are the
  node's own.
- A cancellation of an own segment releases the seat through the
  `Releaser` and counts no carrier as unreachable. Ticketing, documents
  and a division send nothing to the node's own carrier and queue no
  divergence for it. An added segment on the node's own carrier is
  decided the same way.
- Segments of other carriers on the same record are requested over
  their links as before. A node with no `Responder` is unchanged.

## v0.1.99 — An NDC order is a sale in the NDC channel
- An order created over `POST /ndc` now carries the channel `ndc` on its
  booking request, so the record's origin names it and a fare filed for
  NDC sellers can be priced for the order. Before, the channel was
  empty, and a fare restricted to that channel could not be sold through
  it.

## v0.1.98 — A booking that carries its seller's quote
- `gateway.BookingRequest.Quote` is the fare as the seller's own engine
  priced it. A node with `Gateway.AcceptQuotes` set stores it on the
  record and does not price again, after it checks that the quote covers
  the booking's passengers and air segments in the classes booked. This
  is how a booking made from a shopping engine's answer keeps the price
  the traveller was shown. A node that does not accept quotes ignores
  the field and prices the booking itself, as before.
- An ingress test no longer dials a probe connection at a listener whose
  `max_connections` is 2. The probe held one of the 2 places, and the
  test failed about once in 150 runs under the race detector.

## v0.1.97 — Fare components and priceable units, the point of sale, minimum connecting times
- `pkg/fare` prices an itinerary the way a fare engine does. A fare pays
  for one or more consecutive flights (a fare component). Components
  are grouped into priceable units: one way, round trip, open jaw,
  circle trip. `Price` searches every division of the itinerary and
  returns the cheapest whose fares all pass their rules. Before, each
  segment was priced alone under its own market's fare, so a connection
  cost the sum of two local fares and no rule reached past its segment.
  The model is Carl de Marcken's "Computational Complexity of Air Travel
  Planning" (ITA Software, 2003), and the tests price that paper's
  examples: the $2,000 and $1,800 ways to pay for the same three
  flights, the H14ESNR fare with its days, routing, surcharges and
  combinations, and the four flights that sell as two open jaws when
  the circle trip fails its advance purchase.
- Rules by ATPCO category: day and time (2), season (3) and blackouts
  (11), flight application with partner carriers and their booking
  classes (4), advance purchase measured to the first flight of the
  priceable unit (5), minimum and maximum stay and the Saturday night
  (6, 7), stopovers by the length of the wait (8, 9), combinations
  (10), surcharges (12), sales restrictions by country, channel, agency
  and account (15, 35) and penalties (16). A routing names the points a
  fare may connect at. A fare is good in both directions unless it is
  `Directional`, and a `RoundTrip` fare may not be sold one way.
- `Request.Open` turns the pricing into a lowest-fare search: it chooses
  each segment's class from the ones that can be sold. `Request.Sale` is
  the point of sale. The quote carries its fare components, its
  priceable units and the fare calculation line a ticket prints.
- A through fare is divided between its segments by their miles. A tax
  marked `CarrierImposed` (YQ, YR) is totalled apart, because it is the
  carrier's revenue. A tariff that implements `Taxer` gives the taxes
  for an itinerary and not only for a carrier.
- `gateway.BookingRequest` gains `Country`, `Account` and `PricedAt`.
  The record's origin keeps the point of sale, the pricing is for it,
  and a quote made earlier is honoured for `Gateway.QuoteValidity`.
  `pnr.Pricing` keeps the fare calculation, the fare components and the
  carrier-imposed fees. `Gateway.Miles` supplies sector mileage.
- `inventory.Controller.Value` is the carrier's own estimate of what a
  request brings it, net of what the channel costs. A request for one
  leg is nested in the class its net value covers. A seat therefore
  stays on sale in the carrier's own channel after it closes in a
  dearer one.
- `pkg/mct` is new: minimum connecting times to IATA's SSIM chapter 8
  (March 2021), which IATA publishes free. It reads and writes the
  200-byte transmission file, holds station standards, exceptions and
  suppressions, and answers for a connection by the chapter's hierarchy
  of 31 data elements, its codeshare rules, its global defaults and the
  connection-building filter. The tests use the chapter's sample
  records and its worked examples. The fuzzer found that a record with
  an invalid status was written and then refused on reading.
- `prorate.Divide` values each coupon of a fare component under the
  terms two carriers have agreed: a fixed amount, a share of the fare
  or of the local fare, a floor or a ceiling, and a service charge or
  codeshare commission. Coupons without terms share the rest by
  straight rate. `Coupon` gains `Local`, so a literal without field
  names no longer compiles.

## v0.1.96 — A crew member's history, cabin crew, and what a duty pays
- `crew.History` is a crew member's past as a tracking store holds it:
  block time and flight duty time inside a window, the last duty, and
  the longest time free of duty. `crew.Record` is the exact form, every
  period kept; a store with its own layout implements the interface.
- `Duty.Admits(h)` checks a duty against a history: the duty's own
  Table A and B limits, ten hours of rest before report (§117.25(e)),
  thirty hours free in the 168 before it (§117.25(b)), and the four
  cumulative limits of §117.23 with the duty added: 100 hours of flight
  time in any 672, 1,000 in 365 calendar days, 60 FDP hours in any 168,
  190 in any 672. Each limit is evaluated where it is highest, which for
  block time can be a middle leg's arrival. `Rules.Remaining` is the
  headroom a member has left. A reserve period is duty for rest and not
  FDP. The text is the eCFR's of 15 October 2026.
- `crew.Part121Cabin` is 14 CFR 121.467(b) for flight attendants: 14
  hours of scheduled duty with the minimum complement, 16, 18 or 20 with
  more; 10 hours of rest, 12 after a duty over 14; 24 hours free in any 7
  calendar days. It limits the duty as scheduled, because (b)(14) does.
  `crew.MinFlightAttendants` is §121.391(a).
- `crew.PayRules` prices a duty under a labour agreement: credit is the
  greatest of block, duty rig, trip rig and the minimum day; pay
  protection credits the schedule when the day flew less or was
  cancelled; credit beyond the schedule's and a duty on a day off are
  paid at the agreement's premiums; per diem by the hour away from base;
  deadhead legs at a share of their block. The shape is section 11.D of
  APFA's public On-Duty Contract Guide (2016), and a test uses its
  numbers. The numbers in use are the caller's.

## v0.1.95 — A flight's classes without a walk of the book
- `inventory.SoldByClass` walked every sold-class key the inventory held
  and matched a prefix, so a carrier with a filled book paid a scan of
  the whole for every flight asked about: a four-hundred-flight carrier's
  state took minutes. The classes are indexed by pool now, kept in step
  with every sale, seed, release and reset, and the answer costs the
  pool's classes.

## v0.1.94 — Safe to face the internet
A security pass over everything a stranger can reach, from a switch port
on the public internet to the console behind a proxy. Nothing here changes
a private deployment's behaviour unless it asks for it.
- `ingress` (by-hello TCP): `require_token` refuses a hello from any peer
  that has no token on the listener, so a stranger cannot take a tokenless
  peer's name and displace its live session; token comparison is constant
  time; `idle_timeout` reaps a link that has sent nothing for that long;
  `max_connections` (4096 unless set) closes the door on newcomers rather
  than the process; every session closes when the listener's context
  ends. Rejections are counted by reason (`no_token`, `bad_token`,
  `too_many_connections`).
- `transport.Server` (trunk links): the same `IdleTimeout` and
  `MaxConnections`, so a stalled peer cannot pin a frame buffer and a
  goroutine for ever.
- `transport.Sentinel` checks its bound while reading, not after: a peer
  that never sends the terminator is cut at `Max`, where before the whole
  stream was buffered first.
- `http.admin_token`: when set, every request that changes the system or
  reads its records (booking, cancelling, refunds, tickets, departure
  control, replay, queues, the export, records and messages, `/ndc`)
  needs `Authorization: Bearer`; status, flights, availability and
  health stay open. Unset keeps the console as open as it was, with a
  warning at startup when it is. `$NAME` reads the environment.
- The console's `http.Server` has read, idle and header bounds, serves
  TLS when `http.tls` is configured (it was parsed and ignored), and warns
  when it is about to serve cleartext beyond loopback.
- `/api/queue/{name}?limit=` is clamped to 10,000 and the memory store no
  longer pre-sizes by a caller's number; the departure-control handlers
  bound their bodies like every other POST; `/api/stream` holds at most
  256 subscribers.
- `ndc.soapBody` folded case with `strings.ToLower`, whose result can be a
  different length from its input on invalid UTF-8, and then sliced the
  original: a crafted `POST /ndc` panicked the handler. It folds ASCII
  only now. `pnl.ParseName("")` panicked on the empty item.
- `store.Pruner`: `PruneRecords(ctx, keep)` retires the records a caller's
  policy rejects, with their events and queue items -- a host's retention
  is the host's to decide (a flown journey, a settled ticket), and the
  memory store had only a size cap and a purge by update time.
- Fuzz harnesses for every parser that reads the wire or a file (21
  packages), seeded from their sample messages; the two crashers they
  found are the fixes above, and their inputs stay as regression seeds.

## v0.1.93 — The desk runs the ground story
- `ops.Desk.BuildNameList` and `SendNameList`: the PNL for a departure
  from the node's own book -- a party per record with its locator, service
  requests and ticket numbers -- opening the flight at the node's station
  and copied to the configured addresses. `Desk.Run` is the whole ground
  story now: name list, every passenger accepted with a bag, the counter
  closed, the cabin boarded, the door closed with the load, the closure's
  messages sent. On the console: `POST /api/ops/flight/{flight}/{date}/{board}/pnl`
  and `.../run`, so a timetable outside the node -- a person, an agent, a
  world -- can keep the hours.

## v0.1.92 — gofmt

## v0.1.91 — The links map under a lock
- A link added while running wrote the node's links map while LivePeers
  read it; the race detector caught it in a world joining another. The
  map is snapshotted under a lock wherever it is read.

## v0.1.90 — Links added while running are dialled
- `ReloadPeers` with a `link_dial` peer on a running node dials it at
  once, under the context Start was given, instead of waiting for a
  restart; a reloaded peer's token is set on the listeners. Two switches
  that came up unaware of each other are trunked at runtime and a message
  crosses -- what two worlds joining need.

## v0.1.89 — The desk on the console
- `GET /api/ops` on a node with an operations desk: the schedule as
  loaded, the slots flow management has given its flights, the movements
  filed, and where they go. 404 on a plain gateway.

## v0.1.88 — The operations desk
- `pkg/ops`: a carrier's operations desk in a node that runs the carrier
  for real. The schedule loads from the SSIM chapter 7 file; a
  `dcs.Station` opens flights from the carrier's own name lists with the
  schedule's aircraft; the aircraft's OOOI reports from the datalink
  provider become the MVTs (AD with the ETA, AA, delay 93 against
  schedule) sent to the configured addresses; the towers' and the Network
  Manager's messages are filed against the callsign. `ops:` in the
  configuration (`schedule`, `via`, `movements_to`, `accounting_code`)
  wires it as the gateway's Ground and the console's departure control.
  Without it a bare `jetwayd` dialling a world as one of its carriers flew
  aircraft nobody could see.

## v0.1.87 — A peer's token at runtime
- `Node.SetPeerToken` sets or clears a peer's link token on every
  hello-identified listener and cuts the link the peer holds, so a world
  can hand a carrier to someone's node without a restart.

## v0.1.86 — Link tokens
- `Peer.Token` in the configuration, `Hello.Token` on the wire: a listener
  that identifies subscribers by hello refuses a link that names a peer
  with a token and does not present it, before any message, counted as
  `bad_token`. The dialling side sends the token configured for the peer.

## v0.1.85 — Flow management and crew legality
- `pkg/atfm`: the Network Manager's slot messages in ADEXP -- SAM, SRM,
  SLC, FLS, DES and the operator's replies -- to EUROCONTROL's public ATFCM
  Users Manual, tested against its examples verbatim; REGCAUSE with Annex
  D's IATA correlation. The gateway hands a slot to a Ground that
  implements `ATFMReceiver`.
- `pkg/crew`: 14 CFR Part 117 flight time and flight duty period limits,
  the two-hour extension and the ten-hour rest; a duty checked as planned
  and again as the day runs late.

## v0.1.84 — The network's bid prices
- `inventory.Controller.BidPrice`: a caller's leg valuations (the network
  programme's duals) replace the ladders' displacement cost in bid-price
  control, consulted before the inventory lock.

## v0.1.83 — Memos, tracing files, the network programme
- `pkg/bsp`: agency debit and credit memos with BKS45 naming the related
  document, issue date, coupon and reason.
- `pkg/baggage`: AHL, OHD and FWD tracing files and the match between a
  missing bag and one found, as a profile from public training material.
- `pkg/inventory`: `Simplex` and `NetworkBidPrices`, the deterministic
  network programme whose leg duals are bid prices; tested on a two-leg
  example worked by hand.

## v0.1.82 — The agents' side of settlement
- `pkg/bsp` RET: the agent reporting data file of DISH 23 chapter 5,
  written and read.

## v0.1.81 — Bid-price control
- `Inventory.Network`: a connecting itinerary is accepted only when its
  fare covers the sum of its legs' bid prices from the EMSR-b ladders;
  unpriced records are left to the ladders.

## v0.1.80 — Exchanges
- `Gateway.Exchange` reissues a ticket over the live itinerary; the old
  coupons are marked exchanged, the new document carries the original
  issue in BKS46 and the old value as its form of payment (EX).

## v0.1.77 to v0.1.79 — Proration, refunds, the rush bag
- `pkg/prorate`: straight rate proration by mileage and the interline
  service charge.
- `Gateway.Refund`: open coupons refunded, used ones left used; the plan
  reports the refund reversed.
- `baggage.KindBUM`: the unaccompanied bag message ahead of a rushed bag.

## v0.1.72 to v0.1.76 — Settlement, ticket advice, deadlocks
- `pkg/bsp` HOT: the settlement file of IATA's public DISH 23 handbook,
  column by column, over-punch signed, tested against its figures.
- SSR TKNE ticket advice to teletype carriers, fitted to the Type B line.
- `Inventory.SoldByClass`; ladders fetched before the inventory lock, after
  a forecaster reading sold counts under the lock deadlocked.

## v0.1.69 to v0.1.71 — Two switches
- `link_dial` egress: a dialled, bidirectional link held open to another
  node; `via` routing sends the other switch's subscribers down it.
- Relaying nodes use a non-blocking outbox (a reader on a writer's trunk
  deadlocked); a message crosses a trunk once and is never returned down
  the trunk it arrived on; the sessions sender reports congestion.

## v0.1.66 to v0.1.68 — PNRGOV, revenue management, the SSIM file
- `pkg/padis` PNRGOV push, tested against IATA's guide verbatim; ASM TIM
  retimes the sold segments to TK.
- `inventory.EMSRb` and `Controller`: nested authorisations from a demand
  forecast by class, checked against the normal table.
- `pkg/ssim` chapter 7 file, written and read to the layout two open
  parsers share; a fuzzer found a newline-in-field defect.

## v0.1.65 — An aircraft substitution at departure control
- `Station.ChangeEquipment` rebuilds an open flight's cabin from a new
  aircraft type: every accepted or boarded passenger keeps their seat if
  the new cabin has it in the same compartment, is re-seated in their
  compartment if not, and goes to standby -- denied boarding, with an
  alert -- when the smaller aircraft has no seat left. Boarded first, then
  by sequence. A closed flight cannot change aircraft.

## v0.1.64 — Advance passenger information
- `pkg/paxlst`: the UN/EDIFACT PAXLST an airline sends a border control
  agency, built and parsed to the public WCO/IATA/ICAO implementation guide
  (v6.0) and tested against its three worked examples verbatim; UNG/UNE
  framing; `ParseDOCS` reads a record's SSR DOCS into the travel document.
- `gateway.APISFor` builds the flight-close list from departure control's
  manifest: boarded passengers, names without titles, seat, sequence, bags
  and tags, the document where the record carried one and "not verified"
  where it did not. `Gateway.SendAPIS` sends it; `Gateway.APIS` hears one
  when the node stands for an agency.

## v0.1.63 — Through check-in matches the name when the locator is not ours
- `Station.ThroughCheckIn` falls back from locator-and-surname to surname
  and given name: the requesting carrier holds its own locator for the
  booking, not the receiving carrier's, and the first end-to-end run
  refused every passenger for it.

## v0.1.62 — Through check-in answers find their way back
- A DCRCKA is addressed to the UNB sender of the request, so through a
  switch it reaches the requesting carrier rather than the network; a
  DCQCKI is addressed to the receiving carrier whatever link carries it.
- `dcs.Connection` carries the seat, sequence, carrier and any refusal the
  other flight's departure control answered with; `Station.RecordOnward`
  writes them.

## v0.1.61 — Inter-airline through check-in
- `pkg/iatci`: the IATCI dialogue between two departure-control systems,
  DCQCKI request and DCRCKA response, built and parsed element by element
  from the PADIS release 01.1 structures as publicly mirrored (LOR, FDQ,
  PPD, PRD, PSD, PBD, PSI, PAP; FDR, RAD, ERD, WAD, FSD, PFD). Inferred,
  closely: the members-only implementation guide was not consulted.
- `dcs.Station.ThroughCheckIn` accepts another carrier's connecting
  passengers on our flight by locator and surname, seats them, records the
  inbound connection and the connecting bags, and refuses per passenger
  with the IATCI error codes.
- The gateway answers a DCQCKI through `Gateway.ThroughCheckIn` (a
  `dcs.Station` fits) and sends one with `RequestThroughCheckIn`; answers
  reach `ThroughCheckInResponses`. Without a handler it says so (702).

## v0.1.60 — The archive export
- `GET /api/admin/export` streams every record a node holds as
  newline-delimited JSON, oldest first, and `jetwayctl export --out` writes
  it to a file: the weekly logical export the production plan takes before
  retirement drops the day, and a restore drill's input. `store.Exporter`
  is implemented by both backends.
- `dcs.Flight.Reconciliation` keeps the door's bag reconciliation on the
  flight, so a console can show it after the fact.

## v0.1.59 — Bag reconciliation at the door, and three production remainders
- `CloseFlight` reconciles the hold against the cabin: every bag the
  sortation system reported loaded must belong to a boarded passenger.
  `Closure.Reconciliation` names unaccompanied bags (loaded, passenger did
  not fly) and short-shipped ones (boarded, never loaded);
  `CloseOptions.RequireReconciled` holds the door with
  `ErrUnreconciledBags` until they are pulled. Unaccompanied bags come off
  the load either way.
- `/readyz` fails when the spool's oldest unflushed entry is older than
  `node.SpoolReadyAge` (30 s): the store is not keeping up.
- An ingress drain waits for every session's outbox to empty before
  closing the sockets, so answers already queued reach their partners.
- `peers[].rate_limit` and `burst` pace one peer's reader instead of the
  ingress's share.

## v0.1.58 — Frames in the hello's burst are kept; congestion clears when the writer has caught up
- The link server read a peer's hello through a buffered reader and then
  started a fresh one on the connection, so frames sent in the same burst
  as the hello were silently lost, and a frame split across the two came
  out as garbage and closed the link. The link now reads on through the
  handshake's reader. Found as a one-in-ten failure of the outbox test.
- An outbox marked congested stays so until its queue is empty, not half
  drained. Clearing at half left a slowly draining peer flapping, and each
  flap cost the next sender -- usually a read loop -- a full SendTimeout
  wait; on the recorded day that was the switch stalling five seconds at
  a time on every link to a slow distribution system.

## v0.1.57 — The console shows the fare
- A record's pricing is on its detail: total, base and taxes in the
  filing's currency, each passenger's fare bases and amount, and the fare
  basis on every segment. Records had carried prices since v0.1.42; the
  console had not shown them.

## v0.1.56 — A drain that tolerates a frame arriving as it starts
- The ingresses' in-flight counter is no longer a `sync.WaitGroup`, which
  forbids `Add` while a `Wait` is in progress at zero; a frame can arrive
  on any link at the moment a drain begins, and the race detector caught
  it on the multi-machine test. An atomic counter with a polling wait
  replaces it.

## v0.1.55 — Look before locking the catalogue
- Before creating a daily partition the store checks, under a share lock,
  whether the default partition already holds rows of that day. Creating
  a partition scans the default partition under a lock that stops every
  reader; on the recorded day that stalled every query for two minutes
  every five. An occupied day is not retried for an hour, since only
  retirement can change it.

## v0.1.54 — A write survives a partition that cannot be made
- Daily partition creation runs once per day per process on its own
  two-minute deadline; a writer waits only as long as its own context
  allows, and a partition that cannot be made (the default partition
  already holds rows of that day, or the catalogue is slow) sends the row
  to the default partition and is not retried for five minutes.
  `jetway_store_partition_failures_total{day}` counts it. Found on the
  recorded day, where every booking died on the first record of a day
  whose 1.4 million filled rows sat in the default partition.

## v0.1.53 — Inventory metrics and a fair ingress
- `jetway_inventory_decisions_total{carrier,status}` counts sell answers;
  `Inventory.Publish` adds per-carrier sold, waitlisted and full-cabin
  gauges read at scrape time.
- `ingress.total_rate_limit`/`total_burst` cap an ingress across its peers.
  Each peer is paced to its own `rate_limit` first, so one flooding peer
  cannot take the others' share.

## v0.1.52 — A bounded spool
- `spool.max_entries` (default 100000) bounds the write-ahead spool; a full
  spool refuses the message (`spool.ErrFull`) so the partner retransmits,
  rather than acknowledging what may never be stored.

## v0.1.51 — The lease is released after the drain
- A holder that is shutting down keeps the lease until `Drain` (or `Close`)
  has quieted its links, so a standby never binds while the old holder
  still has answers in flight.

## v0.1.50 — Peers without a restart
- `Node.ReloadPeers` adds the peers a new config names; `jetwayd` does it
  on SIGHUP. Removing a peer is still a restart: an open link is a promise.

## v0.1.49 — Rate limits and the spool by default
- `ingress.rate_limit` and `burst` cap what one peer may send on a TCP
  ingress, applied by pacing the reader so the peer's own link pushes back;
  nothing is dropped.
- The write-ahead spool is on by default (`spool/`); a harness that wants
  memory only turns it off. (This release shipped without its changelog
  entry; it is here.)

## v0.1.48 — One writer per system
- `config.Lease`: when enabled, a node binds its links only while it holds
  the system's lease in the store (`store.Leaser`, migration 0009), renews
  it at a third of the term, stands by while another process holds it, and
  takes over when the holder lets it lapse or releases on shutdown.
  `/readyz` is not ready while standing by. `node.Options.Store` lets a
  harness share one store between nodes, which is how it is tested.

## v0.1.47 — Readiness, retirement, and outbox metrics
- `/readyz` fails when the store cannot be reached; `store.Pinger` on every
  backend.
- `POST /api/admin/retire` and `jetwayctl retire --before` run retention as
  an operation; `store.Retirer` names the stores that retire by day.
- `jetway_outbox_depth{peer}` and `jetway_outbox_congested_total{peer}`.

## v0.1.46 — Revenue by leg
- `Store.RevenueByLeg`: what the live priced records paid per leg,
  operating carrier, flight, date and boarding point, a record's total
  shared evenly across its air segments. A revenue ledger rebuilds from it
  when a system starts with a book already full.

## v0.1.45 — v0.1.44, with its test right
- v0.1.44 shipped with a test that wanted the coupon reference stripped
  from the ticket; departure control keeps it, as the ETL needs it. Use
  this release.

## v0.1.44 — Elements that name their passenger
- A name item's element may end with the passenger it belongs to, written
  as the item writes the name -- `.R/CHLD HK1 SMITH/TIMMSTR`, `.R/TKNE HK1
  5262000000003C1 SMITH/TIMMSTR` -- and departure control then attaches it
  to that passenger alone. Before this a family's CHLD made every name a
  child, an INFT made every name an infant, and one ticket covered the
  item. An element naming nobody stays the party's. Ticket numbers with the
  airline code hyphenated off are recognised.

## v0.1.43 — Retirement reclaims the default partitions
- `RetireBefore` truncates an emptied default partition, so the space a
  converted book left behind comes back at once instead of waiting for
  vacuum.

## v0.1.42 — Fares, pricing, and the class ladder
- `pkg/fare`: a filing of fares per market and class with basis codes,
  amounts and rules (advance purchase, stay, season, refundability, change
  fee), taxes by kind (percent of base, per segment, per ticket, per
  enplanement), passenger-type discounts, and `Price`, which sells each
  segment under the cheapest fare in its class whose rules the trip meets
  and refuses with the rule named when none does. Carries no fare of its
  own: the filing is the deployment's.
- `Gateway.Tariff` prices every booking the node makes: fare basis on the
  segment, `pnr.Pricing` on the record, the value on each ticket coupon.
  A class with no sellable fare refuses the booking; the wrapped error is a
  `*fare.ErrNoFare`.
- `inventory.Levels`: nested booking-class authorisations per cabin, the
  ladder a revenue management system publishes. A class closes when its
  authorisation is used by it and the classes beneath it, while the cabin
  still sells higher classes; availability reports the class's seats.

## v0.1.41 — The cancelled flight's passenger list
- `Store.FindPNRsEverOnFlight`: every record that ever held a segment on a
  flight, cancelled segments and cancelled records included. The live
  lookup correctly forgets a passenger once their segment is XX; the
  flight's history should not.

## v0.1.40 — Records retire by partition
- Records and their events are partitioned by `purge_at`, the day a record
  may be retired: its last flight plus `Postgres.RetireGrace` (three days
  by default), or a year after creation with no flight. Daily partitions
  are created on demand; `Postgres.RetireBefore` drops every day that has
  passed and clears the queue items left pointing at nothing. Migration
  0008 converts a populated book in place, inside one transaction.
- Locators stay unique per system across partitions by an explicit check;
  the unique index carries the partition key.
- `Purge` (the per-system delete) now takes events and queue items with
  the records, since the foreign keys had to go.
- The migration runner takes an advisory lock and re-checks, so two
  processes booting against one database take turns.

## v0.1.39 — IROPS waits for the answer
- `irops.Engine` treats a seat it asks for as a request until the carrier
  answers. Confirmed: the dead leg and any waitlist this pass took out are
  cancelled and the item is worked. Waitlisted: kept, and the search goes
  on; if nothing confirms, `Rebook` returns `ErrWaitlisted` with the
  waitlists named and the item stays for a person. Refused or unanswered
  within `ReplyTimeout`: the request comes off the record. Before this the
  engine dropped the dead leg on the strength of a request, which, against
  a real inventory, left a passenger holding nothing.

## v0.1.38 — Inventory pools by leg
- The inventory keys a cabin by flight, date and boarding point, and
  `Store.SoldSeats` groups by board: a carrier flies one number over
  several legs a day, and each leg is its own aircraft.

## v0.1.37 — A seat inventory
- `pkg/inventory`: a carrier's seats per cabin. Capacity comes from the
  schedule per flight, date and compartment; booking classes draw on their
  cabin's pool; a full cabin waitlists to a depth, then refuses; a flight the
  carrier does not fly is UN. It answers as `gateway.Responder`, broadcasts
  availability with the seats left, and is rebuilt from the book of record:
  `Seed` counts what a stored segment holds and `Store.SoldSeats` sums a
  carrier's holdings per flight, date, class and status in one query.
- `gateway.Releaser`: a Responder that wants to know when an inbound
  cancellation turned a holding into XX, so the seat sells again. The
  inventory implements it.
- `gateway.Inventory` stays as the demo stand-in it always was.

## v0.1.36 — Links never wait on the peer's window
- Every link's writes go through `transport.Outbox`: a bounded queue drained
  by one writer goroutine, in `transport.Link`, the TCP ingress session and
  the MATIP session. Both ends of a link run their handler inside the read
  loop and often answer what they read; with writes inline, a reader waiting
  for the socket and a peer doing the same was a deadlock that only the
  thirty-second write deadline broke. Filling a recorded day to a holiday
  load found it in the first departure bank. `Send` now returns
  `ErrCongested` when the queue has been full for `SendTimeout`, and fails
  at once while the peer stays congested, so a stopped peer costs a message
  an error rather than a stall. `OutboxDepth` and `SendTimeout` are tunable.

## v0.1.35 — Parts count lines, not names (v0.1.34 shipped with the guard missing; do not use it)
- `pnl.BuildParts` paginates on the lines a folded item renders to, so a
  cabin of families with tickets still fits every part inside the Type B
  envelope. The v0.1.33 fold made a part of fifty names run to seventy
  lines.

## v0.1.33 — Long name items fold
- A name item that does not fit a Type B line -- a family of six with a
  ticket number each -- now folds onto continuation lines indented one
  space: more given names begin with a slash, more elements with a dot.
  `pnl.Parse` reads the continuation back into one item, `pnl.NameLines`
  is the folded form, and the PSM and PTM write it too. Found by filling a
  recorded day to a holiday load: the first real family broke the encoder.

## v0.1.32 — Loading a book of record
- `Store.LoadPNRs` stores many new records in one batch, each at version 1
  with one `loaded` event naming the actor. Postgres streams both tables
  with `COPY` in one transaction; a locator already held fails the whole
  batch and stores nothing. For migrations, restores, and a day's bookings
  seeded before the day runs.
- `gateway.Ground` documentation names the datalink and ATS traffic it
  hands over, alongside the name lists, bag messages and departure output.

## v0.1.24 — Many systems, one database
- `Postgres.Node` returns a view scoped to one system: rows carry the
  system they belong to and every query sees only its own. Migration 0007
  adds the column and makes locators unique per system.
- `store.Split` keeps the message log in one store and the records in
  another.
- `Store.Purge` discards everything older than a moment, per node, on both
  backends.

## v0.1.23
- A movement, name list, bag message or departure message that is
  recognised and then fails to parse goes to the dead letter queue with the
  parser's reason, instead of falling through to the booking grammar.
- PSM names may carry digits.

## v0.1.22
- Relay reflects only a message addressed to its own origin address. A
  message from one of a link's addresses to the link's principal address --
  check-in sending final sales home to reservations -- is delivered.

## v0.1.21 — Departure control
- New `dcs` package: a Station opens flights from the PNL, applies ADLs,
  accepts and seats passengers, tags bags, boards, offloads, closes; builds
  PFS, PTM, PSM, ETL, LDM and CPM; load control by the AHM 560 index method
  with a loadsheet. PSM/PTM/LDM/CPM follow published worked examples; PFS
  and ETL are inferred and labelled so.
- `gateway.Ground` is the seam that hands name lists, bag messages and
  departure output to a consumer; a refusal is recorded against the message
  as rejected with the bytes kept.
- `PeerByAddress` falls back to the carrier whose designator an address
  carries, and relay delivers to other addresses on the arrival link.
- The console gains a Departures view on `/api/dcs/...`.
- `pnl.ParseName` and `pnl.NameLine` are exported for the list family.

## v0.1.15 – v0.1.20
- One shared listener identifies plain-TCP subscribers by their hello
  frame (`by_hello`), so a switch serves a population on one port.
- An evicted message's outcome is not an error to log.
- The switch's bus publishes movements in transit, so an operations display
  can watch the whole sky from the switch.
- The late-confirmation resurrection classes: a KK arriving after an XX no
  longer revives a cancelled booking, and a stray reply matching only an
  external locator is resolved amend-only and peer-scoped.

## v0.1.14
- The `/api/insights` aggregate serves a short-TTL snapshot, so twenty open
  consoles cost one computation instead of twenty.
- Migration 0006 partitions the Postgres message log by time when it is
  empty -- a month of history becomes a partition to drop, not millions of
  rows to delete. A log that already holds data is left alone with a notice.

## v0.1.13 — Name lists and bag messages
- New `pnl` package: the Passenger Name List and Additions and Deletions
  List (RP 1707/1708, reconstructed from free documentation), with Type B
  envelope partitioning.
- New `baggage` package: the Baggage Source and Baggage Processed messages
  (RP 1745), unknown elements carried verbatim.
- The gateway classifies both on ingest and keeps them away from the
  booking grammar.

## v0.1.12 — The availability cache advises; it never bars the door
- A locally exhausted free-sale count no longer fabricates a "carrier
  reported closed" refusal; the next booking asks the carrier.
- A genuine carrier Closed bars free sale but not the request -- the
  carrier answers, often with the waitlist the old shortcut denied.

## v0.1.11 — MATIP client
- The MATIP package gained the initiating side: a reconnecting client with
  the same contract as the plain transport client, so airline hosts can
  dial in over RFC 2351.

## v0.1.10 — Names outside the wire charset are refused at the counter
- A surname no wire format can carry (underscores, accents) is refused at
  booking validation instead of being accepted and stranded at HN forever.

## v0.1.9 — A clock seam
- Gateway, Bus and both stores take an optional `Now func() time.Time`;
  every stamped timestamp reads through it, so simulations can drive time
  and replays can pin it.

## v0.1.8 — LivePeers means sessions
- `LivePeers` no longer folds in the router's configured egress list, which
  never shrinks; a dead link now reads as dead.

## v0.1.7 — Idle links die with their context
- Both transport sides close the conn via `context.AfterFunc`, so
  cancelling a quiet link actually takes it down.

## v0.1.6 — Cancellations stay cancelled
- EDIFACT cancels carry message function 1 (cancellation) and are applied
  as advisories, never answered as sells.
- `Recompute` derives liveness from the rescode vocabulary: refusals and
  cancellations are dead, unknown codes stay live.

## v0.1.5 and earlier
- v0.1.5: bus publishes under the read lock (subscribe/publish race).
- v0.1.4: the console serves from any path prefix.
- v0.1.3: movement events carry the diversion airport.
- v0.1.2: flight keys split at the designator, so U2 and other
  alphanumeric designators route correctly.
- v0.1.1: embedders can extend the console mux.
- v0.1.0: first public cut -- Type B/AIRIMP and EDIFACT/PADIS gateways, the
  PNR store, queues, sweeps, AVS, MVT, SSM/ASM, NDC, MATIP ingress, the
  live console.
