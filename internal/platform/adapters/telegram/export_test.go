package telegram

// NewAt is New with another Bot API address, for tests with a pretend Telegram.
func NewAt(token, endpoint string) *Adapter {
	a := New(token)
	a.endpoint = endpoint
	return a
}
