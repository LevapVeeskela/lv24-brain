package qdrant

// SetMaxBodyBytes lets tests use a small response cap instead of allocating
// MaxBodyBytes.
func SetMaxBodyBytes(s *Source, limit int64) { s.setMaxBodyBytes(limit) }
