package client

import (
	"image"
	"testing"
	"time"
)

// waiting has a picture come now, and gives the queue where it waits. It cannot be decoded: the
// readers of these tests have no decoder, and would panic.
func waiting(c *Client) *queue {
	q := newQueue("jpeg")
	q.add(arrived{data: []byte("A"), whole: true, turn: c.turn()}, time.Time{})
	return q
}

func TestAJPEGOfARestIsNotDecoded(t *testing.T) {
	for name, comes := range map[string]func(*Client) *queue{
		"before one that goes on": func(c *Client) *queue {
			q := waiting(c)
			c.Rest(true)
			return q
		},
		"before one that ended": func(c *Client) *queue {
			q := waiting(c)
			c.Rest(true)
			c.Rest(false)
			return q
		},
		"during one that goes on": func(c *Client) *queue {
			c.Rest(true)
			c.Rest(true)
			return waiting(c)
		},
		"during one that ended": func(c *Client) *queue {
			c.Rest(true)
			q := waiting(c)
			c.Rest(false)
			return q
		},
		"before the last of two": func(c *Client) *queue {
			c.Rest(true)
			c.Rest(false)
			q := waiting(c)
			c.Rest(true)
			c.Rest(false)
			return q
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := &Client{}
			c.paint(&reader{alone: true}, comes(c))
			if stats := c.Stats(); stats != (Stats{Rested: 1}) {
				t.Errorf("%+v, want one rested", stats)
			}
		})
	}
}

func TestAPictureThatWasInTheDecoderAsARestBeganIsNotGiven(t *testing.T) {
	before, after := image.NewRGBA(image.Rect(0, 0, 1, 1)), image.NewRGBA(image.Rect(0, 0, 1, 1))
	c := &Client{}
	came := c.turn()
	c.Rest(true)
	c.Rest(false)
	c.show(before, time.Time{}, came)
	if _, ok := c.Latest(); ok || c.Stats() != (Stats{Rested: 1}) {
		t.Errorf("given: %v, with %+v, want one rested", ok, c.Stats())
	}
	came = c.turn()
	c.Rest(false)
	c.show(after, time.Time{}, came)
	if p, ok := c.Latest(); !ok || p.Image != after || p.Number != 1 {
		t.Errorf("%+v, given: %v, want the one that came after the rest, as number 1", p, ok)
	}
}
