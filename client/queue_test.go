package client

import (
	"runtime"
	"testing"
	"weak"

	"github.com/bstkhq/go-camcast/internal/video"
)

func names(q *queue) (out string) {
	for p, ok := q.pop(); ok; p, ok = q.pop() {
		out += string(p.data)
	}
	return out
}

func TestTheDoubtsOfAPictureThatIsDroppedGoWithTheNextWholeOne(t *testing.T) {
	q := newQueue("h264")
	whole := func(doubts int) compressed {
		return compressed{arrived: arrived{data: []byte("A"), whole: true, doubts: doubts}}
	}
	for range q.room {
		q.push(whole(1))
	}
	q.push(compressed{arrived: arrived{data: []byte("b")}})
	q.push(whole(2))
	if p, ok := q.pop(); !ok || p.doubts != q.room+2 {
		t.Errorf("%+v, want the doubts of all", p)
	}
}

func TestQueueNeverGivesAPictureWithoutTheOnesItNeeds(t *testing.T) {
	q := newQueue(video.H264)
	q.push(compressed{arrived: arrived{data: []byte("a")}}) // Before any whole one.
	q.push(compressed{arrived: arrived{data: []byte("B"), whole: true}})
	q.push(compressed{arrived: arrived{data: []byte("c")}})
	q.broken()
	q.push(compressed{arrived: arrived{data: []byte("d")}})
	q.push(compressed{arrived: arrived{data: []byte("E"), whole: true}})
	q.push(compressed{arrived: arrived{data: []byte("f")}})
	if got := names(q); got != "BcEf" {
		t.Errorf("gave %q, want BcEf", got)
	}
}

func TestQueueOfASlowDecoderStartsAgainAtAWholePicture(t *testing.T) {
	q := newQueue(video.H264)
	q.push(compressed{arrived: arrived{data: []byte("A"), whole: true}})
	skipped := 0
	for range 40 {
		skipped += q.push(compressed{arrived: arrived{data: []byte("b")}})
	}
	q.push(compressed{arrived: arrived{data: []byte("C"), whole: true}})
	if got := names(q); got != "C" || skipped != 41 {
		t.Errorf("gave %q and skipped %d, want C and 41", got, skipped)
	}
}

func TestQueueForgetsWhatItSkips(t *testing.T) {
	q := newQueue(video.H264)
	var pictures []weak.Pointer[byte]
	skipped := 0
	for i := range 31 {
		data := make([]byte, 32<<10)
		pictures = append(pictures, weak.Make(&data[0]))
		skipped += q.push(compressed{arrived: arrived{data: data, whole: i == 0}})
	}
	if skipped != 31 {
		t.Fatalf("%d pictures skipped, want the 30 that waited and the one that had no room", skipped)
	}
	runtime.GC()
	for i, p := range pictures {
		if p.Value() != nil {
			t.Errorf("picture %d is kept", i)
		}
	}
	q.push(compressed{arrived: arrived{data: []byte("B"), whole: true}})
	if got := names(q); got != "B" {
		t.Errorf("gave %q after that, want B", got)
	}
}

func TestQueueOfJPEGKeepsOnlyTheNewest(t *testing.T) {
	q := newQueue(video.JPEG)
	for _, name := range []string{"A", "B", "C"} {
		q.push(compressed{arrived: arrived{data: []byte(name), whole: true}})
	}
	if got := names(q); got != "C" {
		t.Errorf("gave %q, want C", got)
	}
}

func TestQueueSkipsWhatNeedsASpoiledPicture(t *testing.T) {
	q := newQueue(video.H264)
	q.push(compressed{arrived: arrived{data: []byte("A"), whole: true}})
	q.push(compressed{arrived: arrived{data: []byte("b")}})
	q.push(compressed{arrived: arrived{data: []byte("c")}})
	q.push(compressed{arrived: arrived{data: []byte("D"), whole: true}})
	q.push(compressed{arrived: arrived{data: []byte("e")}})
	q.pop()
	if skipped := q.spoiled(); skipped != 2 {
		t.Errorf("skipped %d after A, want b and c", skipped)
	}
	q.pop()
	if skipped := q.spoiled(); skipped != 1 {
		t.Errorf("skipped %d after D, want e", skipped)
	}
	q.push(compressed{arrived: arrived{data: []byte("f")}})
	q.push(compressed{arrived: arrived{data: []byte("G"), whole: true}})
	if got := names(q); got != "G" {
		t.Errorf("gave %q, want G", got)
	}
}
