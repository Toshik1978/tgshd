package sms

import (
	"context"
	"errors"
	"fmt"
	"time"

	"go.uber.org/zap"

	"github.com/Toshik1978/tgshd/pkg/telegram/route"
	"github.com/Toshik1978/tgshd/pkg/zte"
)

type worker struct {
	logger    *zap.Logger
	publisher Publisher
	dest      route.Destination
	conn      ZTE
}

type Publisher interface {
	Publish(ctx context.Context, dest route.Destination, msg string) error
}

type ZTE interface {
	ReadSms(ctx context.Context, del bool) ([]zte.Sms, error)
}

// NewWorker instantiate new SMS worker, forwarding every message to dest.
func NewWorker(logger *zap.Logger, publisher Publisher, dest route.Destination, conn ZTE) *worker {
	return &worker{
		logger:    logger,
		publisher: publisher,
		dest:      dest,
		conn:      conn,
	}
}

func (w *worker) Name() string {
	return "sms"
}

func (w *worker) Duration() time.Duration {
	return 15 * time.Second
}

func (w *worker) Do(ctx context.Context) error {
	messages, err := w.conn.ReadSms(ctx, true)
	errs := make([]error, 0, len(messages))
	errs = append(errs, err)

	//nolint:gocritic // rangeValCopy: iterating messages by value keeps the loop simple; the copy is cheap enough here.
	for _, m := range messages {
		text := "<b>SMS</b>\n\n"
		text += fmt.Sprintf("<i>From</i>: %s\n", escapeText(m.Number))
		text += fmt.Sprintf("<i>Date</i>: %s\n\n", decodeDate(m.Date).Format(time.RFC1123))
		text += escapeText(decodeMessage(m.Content))

		errs = append(errs, w.publisher.Publish(ctx, w.dest, text))
	}

	return errors.Join(errs...)
}
