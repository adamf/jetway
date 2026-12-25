package pnr

// MinGroup is the passengers that make a group. Travelport's help for
// agents says "Ten or more passengers traveling together constitutes a
// group", and Delta's and JetBlue's group pages have the same 10.
const MinGroup = 10

// The service requests of a group. GRPS says that the passengers travel
// together under a common identity. A distribution system sends it to the
// airline when a group record is ended. GRPF names the group's fare.
const (
	SSRGroup     = "GRPS"
	SSRGroupFare = "GRPF"
)

// Group is the group that a record is the booking of. A group record is
// made with a name for the group and a count of seats, and with no
// passenger. The names are added afterwards, and each name takes 1 from
// the count of seats with no name: a reservation system shows the 2
// numbers beside the group's name.
type Group struct {
	// Name is the group's name, as the record's group name element has it.
	Name string `json:"name"`
	// Size is the seats that the group holds: those of its named
	// passengers, and those with no name yet.
	Size int `json:"size"`
}

// Seated is the passengers of a record who hold a seat: each passenger
// but an infant on a lap.
func (p *PNR) Seated() int {
	n := 0
	for _, pax := range p.Passengers {
		if !pax.Infant {
			n++
		}
	}
	return n
}

// Unnamed is the seats of a group record that have no passenger's name
// yet. A record of no group has none.
func (p *PNR) Unnamed() int {
	if p.Group == nil {
		return 0
	}
	return max(0, p.Group.Size-p.Seated())
}
