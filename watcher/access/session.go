package access

// BrowserSessionCheck includes an internal recovery episode for trusted adapters.
type BrowserSessionCheck struct {
	EpisodeID           string
	VerificationPending bool
	NoSavedSearches     bool
}
