package processing

import (
	"context"

	"kal/internal/media"
)

// ByKind sends each media item to the processor registered for its kind.
// Kinds without a processor (videos, for now) have nothing to do and are
// simply marked ready.
type ByKind map[media.Kind]interface {
	Process(ctx context.Context, m media.Media) error
}

func (b ByKind) Process(ctx context.Context, m media.Media) error {
	p, ok := b[m.Kind]
	if !ok {
		return nil
	}
	return p.Process(ctx, m)
}
