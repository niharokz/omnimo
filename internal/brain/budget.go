package brain

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"

	"gitlab.com/niharokz/omnimo/internal/ai"
	"gitlab.com/niharokz/omnimo/internal/filelock"
)

// Spend is what the online AI cost in one calendar month. It is a count of
// Omnimo's own, with the highest prices: the provider's bill is lower or equal.
type Spend struct {
	Month   string  `json:"month"` // 2026-12
	USD     float64 `json:"usd"`
	Answers int     `json:"answers"`
}

// budgetError means that no money may be spent now.
type budgetError struct{ why string }

func (e *budgetError) Error() string { return e.why }

// Spent returns this month's spending.
func (b *Brain) Spent() (Spend, error) {
	now := Spend{Month: time.Now().Format("2006-01")}
	data, err := os.ReadFile(b.cfg.SpendFile())
	if errors.Is(err, os.ErrNotExist) {
		return now, nil
	}
	if err != nil {
		return now, err
	}
	var s Spend
	if err := json.Unmarshal(data, &s); err != nil {
		return now, fmt.Errorf("%s: %w", filepath.Base(b.cfg.SpendFile()), err)
	}
	if s.Month != now.Month {
		return now, nil
	}
	return s, nil
}

// change reads, changes and writes the count, also when `omnimo ask` runs
// beside the bot.
func (b *Brain) change(fn func(*Spend) error) error {
	path := b.cfg.SpendFile()
	unlock, err := filelock.Lock(path+".lock", 5*time.Second)
	if err != nil {
		return err
	}
	defer unlock()
	s, err := b.Spent()
	if err != nil {
		return err
	}
	if err := fn(&s); err != nil {
		return err
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".tmp", append(data, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}

func (b *Brain) price(u ai.Usage) float64 {
	return (float64(u.Input)*b.cfg.OnlinePrice("input") + float64(u.Cached)*b.cfg.OnlinePrice("cached") +
		float64(u.Output)*b.cfg.OnlinePrice("output")) / 1e6
}

// reserve books the most that a call can cost before it is sent, and refuses
// when the month's budget does not have it. settle puts the real cost in its
// place. A call whose answer never came stays booked in full: it may be on
// the bill. When the count cannot be kept, nothing is sent.
func (b *Brain) reserve(r ai.Request) (settle func(ai.Usage, error), err error) {
	size := 0
	for _, m := range r.Messages() {
		size += len(m.Content) + 20
	}
	most := b.price(ai.Usage{Input: int64(size/2 + 1), Output: int64(r.MaxTokens)}) // 2 bytes a token: more than any text has
	month := ""
	err = b.change(func(s *Spend) error {
		if s.USD+most > b.cfg.OnlineBudgetUSD() {
			return &budgetError{fmt.Sprintf("The budget of $%.2f for the online AI is used up this month.", b.cfg.OnlineBudgetUSD())}
		}
		s.USD += most
		month = s.Month
		return nil
	})
	if err != nil {
		var over *budgetError
		if !errors.As(err, &over) {
			err = fmt.Errorf("the count of the spending cannot be kept, so nothing is sent: %w", err)
		}
		return nil, err
	}
	return func(u ai.Usage, askErr error) {
		cost := b.price(u)
		var refused *ai.RefusedError
		if cost == 0 && !errors.As(askErr, &refused) {
			cost = most // no answer, or one without its usage
		}
		if err := b.change(func(s *Spend) error {
			if s.Month == month {
				s.USD = max(s.USD+cost-most, 0)
			} else {
				s.USD += cost
			}
			if askErr == nil {
				s.Answers++
			}
			return nil
		}); err != nil {
			log.Printf("brain: the count of the spending: %v", err)
		}
	}, nil
}
