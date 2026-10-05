package review

// Mode is a repo's ack policy: Standard trusts ack.json beside the review; Signed trusts only a verified signature.
type Mode string

const (
	Standard Mode = "standard"
	Signed   Mode = "signed"
)

// ParseMode reads a stored mode; anything but "signed" is Standard.
func ParseMode(s string) Mode {
	if Mode(s) == Signed {
		return Signed
	}
	return Standard
}
