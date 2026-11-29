package bus

import (
	"context"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// BusMetrics holds the OTEL instruments for bus instrumentation.
type BusMetrics struct {
	PublishCount     metric.Int64Counter
	ConsumeCount     metric.Int64Counter
	ConsumeLatencyMS metric.Float64Histogram
}

// InstrumentedBus wraps any Bus and records publish/consume metrics.
type InstrumentedBus struct {
	Bus
	m BusMetrics
}

// Instrument wraps a Bus with OTEL metrics. If metrics is nil, returns
// the bus unchanged.
func Instrument(b Bus, m *BusMetrics) Bus {
	if m == nil || m.PublishCount == nil {
		return b
	}
	return &InstrumentedBus{Bus: b, m: *m}
}

// Unwrap returns the wrapped bus so callers can reach its optional
// interfaces, such as EventLog.
func (b *InstrumentedBus) Unwrap() Bus { return b.Bus }

func (b *InstrumentedBus) Publish(ctx context.Context, subject string, data []byte) error {
	err := b.Bus.Publish(ctx, subject, data)
	if err == nil {
		b.m.PublishCount.Add(ctx, 1, metric.WithAttributeSet(
			attribute.NewSet(attribute.String("subject", subject))))
	}
	return err
}

func (b *InstrumentedBus) PublishDurable(ctx context.Context, subject string, data []byte, msgID string) error {
	err := b.Bus.PublishDurable(ctx, subject, data, msgID)
	if err == nil {
		b.m.PublishCount.Add(ctx, 1, metric.WithAttributeSet(
			attribute.NewSet(attribute.String("subject", subject))))
	}
	return err
}

func (b *InstrumentedBus) PublishAlert(ctx context.Context, subject string, data []byte, msgID string) error {
	err := b.Bus.PublishAlert(ctx, subject, data, msgID)
	if err == nil {
		b.m.PublishCount.Add(ctx, 1, metric.WithAttributeSet(
			attribute.NewSet(attribute.String("subject", subject))))
	}
	return err
}

func (b *InstrumentedBus) Subscribe(subject string, handler Handler) error {
	return b.Bus.Subscribe(subject, b.wrapHandler(subject, handler))
}

func (b *InstrumentedBus) QueueSubscribe(subject, queue string, handler Handler) error {
	return b.Bus.QueueSubscribe(subject, queue, b.wrapHandler(subject, handler))
}

func (b *InstrumentedBus) PullSubscribe(subject, consumer string, handler AckHandler, opts ...PullOpt) error {
	wrapped := func(ctx context.Context, msg *Msg) error {
		start := time.Now()
		err := handler(ctx, msg)
		attrs := metric.WithAttributeSet(
			attribute.NewSet(attribute.String("subject", msg.Subject)))
		b.m.ConsumeCount.Add(ctx, 1, attrs)
		b.m.ConsumeLatencyMS.Record(ctx, float64(time.Since(start).Milliseconds()), attrs)
		return err
	}
	return b.Bus.PullSubscribe(subject, consumer, wrapped, opts...)
}

func (b *InstrumentedBus) PullSubscribeBatch(subject, consumer string, handler BatchHandler, opts ...PullOpt) error {
	wrapped := func(ctx context.Context, msgs []*Msg) error {
		start := time.Now()
		err := handler(ctx, msgs)
		attrs := metric.WithAttributeSet(
			attribute.NewSet(attribute.String("subject", subject)))
		b.m.ConsumeCount.Add(ctx, int64(len(msgs)), attrs)
		b.m.ConsumeLatencyMS.Record(ctx, float64(time.Since(start).Milliseconds()), attrs)
		return err
	}
	return PullSubscribeBatch(b.Bus, subject, consumer, wrapped, opts...)
}

func (b *InstrumentedBus) PublishDurableAsync(subject string, data []byte, msgID string, headers map[string]string, done func(error)) error {
	counted := func(err error) {
		if err == nil {
			b.m.PublishCount.Add(context.Background(), 1, metric.WithAttributeSet(
				attribute.NewSet(attribute.String("subject", subject))))
		}
		if done != nil {
			done(err)
		}
	}
	return PublishDurableAsync(b.Bus, subject, data, msgID, headers, counted)
}

func (b *InstrumentedBus) wrapHandler(subject string, handler Handler) Handler {
	return func(ctx context.Context, subj string, data []byte) error {
		start := time.Now()
		err := handler(ctx, subj, data)
		attrs := metric.WithAttributeSet(
			attribute.NewSet(attribute.String("subject", subj)))
		b.m.ConsumeCount.Add(ctx, 1, attrs)
		b.m.ConsumeLatencyMS.Record(ctx, float64(time.Since(start).Milliseconds()), attrs)
		return err
	}
}

// StopConsuming forwards to the wrapped bus when it supports it.
func (b *InstrumentedBus) StopConsuming() {
	StopConsuming(b.Bus)
}

func (b *InstrumentedBus) StopPull(subject, consumer string) error {
	return StopPull(b.Bus, subject, consumer)
}
