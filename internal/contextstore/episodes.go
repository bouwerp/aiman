package contextstore

import "github.com/bouwerp/aiman/internal/domain"

// IsEpisode reports whether notes of type t are episodes: handover and review
// bodies. They are searched only on request (context_episodes_fts), never
// matched, never packed, and stay at cold or below.
func IsEpisode(t domain.ContextType) bool {
	return t == domain.ContextTypeHandover || t == domain.ContextTypeReview
}
