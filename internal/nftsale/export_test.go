package nftsale

// ErrWaiting lets the outside tests play a chain step that must wait, such as a gas price above the cap.
var ErrWaiting = errWaiting

// MetadataCacheLen is how many tokens the metadata cache holds.
func (s *Service) MetadataCacheLen() int {
	s.stampsMu.Lock()
	defer s.stampsMu.Unlock()
	return len(s.stamps)
}
