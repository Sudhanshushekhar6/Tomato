package support

import (
	"context"
	"encoding/json/v2"
	"errors"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/Sudhanshushekhar6/Tomato/internal/auth"
	"github.com/Sudhanshushekhar6/Tomato/internal/tracking"
	"github.com/google/uuid"
)

var ErrInvalid = errors.New("invalid question")

type Metrics struct {
	Requests, LatencyMS, Tools, Failures, Fallback, Planned atomic.Int64
	mu                                                      sync.Mutex
	reasons                                                 map[string]int64
}

type Service struct {
	Reader  tracking.Reader
	Model   Model
	Timeout time.Duration
	Log     *slog.Logger
	Metrics Metrics
}

type Answer struct {
	OrderID uuid.UUID  `json:"order_id"`
	Status  *string    `json:"status"`
	Text    string     `json:"answer"`
	Delay   *string    `json:"delay_reason"`
	ETA     *time.Time `json:"eta"`
}

type intent int

const (
	clarify intent = iota
	progress
	delay
)

var (
	lateness = regexp.MustCompile(`(?i)\b(late|delay(ed|s)?|waiting|taking so long|taking too long|slow)\b`)
	status   = regexp.MustCompile(`(?i)\b(where|when|eta|status|arriv(e|al|ing)|pick(ed)?[ -]?up|rider|assigned|assignment|deliver(ed|y)|track(ing)?|paid|ready)\b`)
	private  = regexp.MustCompile(`(?i)[0-9@/=_]|[a-z]{24}|\b(bearer|password|secret|token|address|credentials|api key)\b`)
)

func recognize(question string) intent {
	if lateness.MatchString(question) {
		return delay
	}
	if status.MatchString(question) {
		return progress
	}
	return clarify
}

// The tool set is the structured intent. No free-form answer is consumed.
func validate(calls []Call) (intent, bool) {
	if len(calls) < 1 || len(calls) > 2 {
		return clarify, false
	}
	seen := map[string]bool{}
	for _, c := range calls {
		var args map[string]any
		if seen[c.Name] || json.Unmarshal([]byte(c.Arguments), &args) != nil || args == nil || len(args) != 0 {
			return clarify, false
		}
		seen[c.Name] = true
	}
	switch {
	case seen[snapshotTool] && seen[delayTool]:
		return delay, true
	case len(calls) == 1 && seen[snapshotTool]:
		return progress, true
	case len(calls) == 1 && seen[clarifyTool]:
		return clarify, true
	default:
		return clarify, false
	}
}

func (s *Service) plan(ctx context.Context, question string) intent {
	local := recognize(question)
	if s.Model != nil && !private.MatchString(question) {
		// Leave time within the three-second request budget for local reads.
		timeout := s.Timeout
		if timeout <= 0 {
			timeout = 2500 * time.Millisecond
		}
		deadline, _ := ctx.Deadline()
		modelCtx, cancel := context.WithTimeout(ctx, min(timeout, time.Until(deadline)-300*time.Millisecond))
		calls, err := s.Model.PlanTools(modelCtx, question, tools())
		choice, ok := validate(calls)
		valid := err == nil && modelCtx.Err() == nil && ok && (local == clarify || choice == local)
		cancel()
		if valid {
			s.Metrics.Planned.Add(1)
			return choice
		}
		s.Metrics.Failures.Add(1)
	}
	s.Metrics.Fallback.Add(1)
	return local
}

func (s *Service) Ask(ctx context.Context, p auth.Principal, id uuid.UUID, question string) (answer Answer, err error) {
	if id == uuid.Nil || strings.TrimSpace(question) == "" || utf8.RuneCountInString(question) > 1000 {
		return Answer{}, ErrInvalid
	}
	if err = p.Require(auth.Customer); err != nil {
		return Answer{}, err
	}
	if !time.Now().Before(p.ExpiresAt) {
		return Answer{}, auth.ErrUnauthorized
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	start := time.Now()
	defer func() {
		m := &s.Metrics
		m.Requests.Add(1)
		m.LatencyMS.Add(time.Since(start).Milliseconds())
		reason := ""
		var count int64
		if answer.Delay != nil {
			reason = *answer.Delay
			m.mu.Lock()
			if m.reasons == nil {
				m.reasons = make(map[string]int64)
			}
			m.reasons[reason]++
			count = m.reasons[reason]
			m.mu.Unlock()
		}
		s.Log.Info("support totals", "requests", m.Requests.Load(), "latency_ms", m.LatencyMS.Load(), "tools", m.Tools.Load(),
			"provider_failures", m.Failures.Load(), "fallback", m.Fallback.Load(), "plans", m.Planned.Load(), "reason", reason, "reason_count", count)
	}()
	if err = p.CheckOrder(ctx, s.Reader.DB, id); err != nil {
		return Answer{}, err
	}
	choice := s.plan(ctx, strings.TrimSpace(question))
	if choice == clarify {
		return Answer{OrderID: id, Text: "Please ask about your order's progress, arrival estimate or delay."}, nil
	}
	bound := boundTools{s, p, id}
	current, ev, err := bound.read(ctx, choice == delay)
	if err != nil {
		return Answer{}, err
	}
	answer = Answer{OrderID: id, Status: &current.Status, ETA: current.ETA, Text: describe(current)}
	if choice == delay {
		if reason := classify(current, ev); reason != "" {
			answer.Delay = &reason
			if current.Status == "READY" && current.Assigned && ev.assignedAt != nil {
				answer.Text += " The rider was assigned at " + ev.assignedAt.UTC().Format(time.RFC3339) + "."
			}
			if reason == "OFFER_TIMEOUT" && ev.repeated {
				answer.Text += " Multiple rider offers have expired without acceptance."
			} else {
				answer.Text += " " + explanations[reason]
			}
		}
	}
	return answer, nil
}

func describe(s tracking.Snapshot) string {
	var text string
	switch s.Status {
	case "PLACED":
		text = "Your order was placed."
		if s.Kind == "PAID" {
			text += " Payment was received."
		}
	case "ACCEPTED":
		text = "The restaurant accepted your order. Pickup is pending."
	case "READY":
		text = "Your order is ready."
		if s.Assigned {
			text += " A rider is assigned. Pickup is pending."
		} else {
			text += " No rider is assigned yet."
		}
	case "PICKED_UP":
		text = "Your rider picked up your order."
	case "CANCELLED":
		return "Your order was cancelled."
	case "DELIVERED":
		if s.ETA == nil {
			return "Your order was delivered."
		}
		return "Your order was delivered at " + s.ETA.Format(time.RFC3339) + "."
	}
	if s.ETA != nil {
		text += " Estimated arrival is " + s.ETA.Format(time.RFC3339) + ". This time may change."
	} else if s.Assigned {
		text += " A current rider location and arrival estimate are unavailable."
	} else {
		text += " An arrival estimate is unavailable."
	}
	return text
}

var explanations = map[string]string{
	"PAYMENT_PENDING":  "Payment confirmation is pending.",
	"RESTAURANT_WAIT":  "More than five minutes have passed since payment without restaurant acceptance.",
	"PREPARATION":      "More than fifteen minutes have passed since acceptance and the restaurant has not marked the order ready.",
	"NO_RIDER":         "No eligible rider was found on the last search.",
	"OFFER_TIMEOUT":    "The latest rider offer expired without acceptance.",
	"RIDER_OFFLINE":    "There is no recent rider heartbeat.",
	"IN_TRANSIT_DELAY": "More than thirty minutes have passed since pickup. The cause is unknown.",
	"UNKNOWN":          "The available information does not establish a reason for delay.",
}
