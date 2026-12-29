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
	whole := func(id uint32, content byte, times int) compressed {
		of := doubts{{parameters{kind: 8, id: id, unit: []byte{0x68, content}}, times}}
		return compressed{arrived: arrived{data: []byte("A"), whole: true, doubts: of}}
	}
	q.push(whole(0, 1, 3)) // Others take their place later.
	for range q.room - 1 {
		q.push(whole(0, 2, 1))
	}
	if skipped := q.push(compressed{arrived: arrived{data: []byte("b")}}); skipped != q.room+1+3 {
		t.Errorf("%d skipped, want the %d that waited, the last one and three doubts", skipped, q.room)
	}
	q.push(whole(1, 1, 2))
	if p, ok := q.pop(); !ok || p.doubts.total() != q.room-1+2 {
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
