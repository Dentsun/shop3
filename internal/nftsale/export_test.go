package nftsale

// MetadataCacheLen is how many tokens the metadata cache holds.
func (s *Service) MetadataCacheLen() int {
	s.stampsMu.Lock()
	defer s.stampsMu.Unlock()
	return len(s.stamps)
}
