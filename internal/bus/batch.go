package bus

import "context"

type BatchHandler func(ctx context.Context, msgs []*Msg) error

type BatchPuller interface {
	PullSubscribeBatch(subject, consumer string, h BatchHandler, opts ...PullOpt) error
}

type AsyncPublisher interface {
	PublishDurableAsync(subject string, data []byte, msgID string, headers map[string]string, done func(error)) error
}

func PullSubscribeBatch(b Bus, subject, consumer string, h BatchHandler, opts ...PullOpt) error {
	if bp, ok := b.(BatchPuller); ok {
		return bp.PullSubscribeBatch(subject, consumer, h, opts...)
	}
	return b.PullSubscribe(subject, consumer, func(ctx context.Context, msg *Msg) error {
		return h(ctx, []*Msg{msg})
	}, opts...)
}

func PublishDurableAsync(b Bus, subject string, data []byte, msgID string, headers map[string]string, done func(error)) error {
	if ap, ok := b.(AsyncPublisher); ok {
		return ap.PublishDurableAsync(subject, data, msgID, headers, done)
	}
	err := publishDurableWithHeaders(b, subject, data, msgID, headers)
	if done != nil {
		done(err)
	}
	return nil
}

type headerPublisher interface {
	publishDurableWithHeaders(ctx context.Context, subject string, data []byte, msgID string, headers map[string]string) error
}

func publishDurableWithHeaders(b Bus, subject string, data []byte, msgID string, headers map[string]string) error {
	if hp, ok := b.(headerPublisher); ok {
		return hp.publishDurableWithHeaders(context.Background(), subject, data, msgID, headers)
	}
	return b.PublishDurable(context.Background(), subject, data, msgID)
}

type PullStopper interface {
	StopPull(subject, consumer string) error
}

func StopPull(b Bus, subject, consumer string) error {
	if ps, ok := b.(PullStopper); ok {
		return ps.StopPull(subject, consumer)
	}
	return b.Unsubscribe(subject, consumer)
}
