package httpcheck

import "github.com/Toshik1978/tgshd/pkg/health/detail"

// evaluate is the value block's outcome on body; zero (Good, no detail)
// without a value block.
func (c *Check) evaluate(body []byte) detail.Outcome {
	if c.value == nil {
		return detail.Outcome{}
	}

	return c.value.Evaluate(body)
}

// bodyVerdict applies expect_body, forbid_body and the value's limits to body;
// ev is the value block's outcome (zero without a block).
func (c *Check) bodyVerdict(good outcome, body []byte, ev detail.Outcome) outcome {
	limit := limitOutcome(ev)

	var reason string

	switch {
	case c.expect != nil && !c.expect.Match(body):
		reason = "body does not match expect_body"
	case c.forbid != nil && c.forbid.Match(body):
		reason = "body matches forbid_body"
	}

	if reason == "" {
		switch {
		case ev.Action != detail.Good:
			return limit
		case ev.Detail != "":
			return outcome{text: ev.Detail, detail: ev.Detail}
		}

		return good
	}

	text := good.text + "; " + reason
	if limit.bad {
		// The breach text already carries the detail.
		return outcome{bad: true, text: text + "; " + limit.text}
	}

	return outcome{bad: true, text: text, detail: ev.Detail}
}

// limitOutcome maps the value's action onto an outcome: Bad (a breach or
// non_numeric: problem) is bad, Unreadable and Ignore are marked, and Good
// is the zero outcome.
func limitOutcome(ev detail.Outcome) outcome {
	switch ev.Action {
	case detail.Bad:
		return outcome{bad: true, text: ev.Reason}
	case detail.Unreadable:
		return outcome{unreadable: true, text: ev.Reason}
	case detail.Ignore:
		return outcome{ignored: true}
	case detail.Good:
	}

	return outcome{}
}
