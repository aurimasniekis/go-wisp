package signin

import (
	"context"
	"fmt"
	"time"
)

// TokenExpiry returns when the API token with this id stops working: the zero
// time for a token that never expires. GET /app reports it.
func (s *Service) TokenExpiry(ctx context.Context, id string) (time.Time, error) {
	r, err := s.tokens.Get(ctx, id)
	if err != nil {
		return time.Time{}, fmt.Errorf("signin: token expiry: %w", err)
	}
	return r.ExpiresAt, nil
}
