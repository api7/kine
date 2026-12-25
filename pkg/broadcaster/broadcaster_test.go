package broadcaster

import (
	"context"
	"testing"
)

// A subscriber that lost an item must not get later ones: a watch would continue
// behind the lost event.
func TestSlowSubscriberGetsNoItemAfterALostOne(t *testing.T) {
	b := &Broadcaster{}
	input := make(chan interface{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := b.Subscribe(ctx, func() (chan interface{}, error) { return input, nil })
	if err != nil {
		t.Fatal(err)
	}
	lost := cap(sub)
	for i := 0; i <= lost; i++ {
		input <- i
	}
	// The input is unbuffered, so this returns after the broadcast of the lost item.
	input <- lost + 1
	for i := 0; i < lost; i++ {
		if item := <-sub; item != i {
			t.Fatalf("expected %d, got %v", i, item)
		}
	}
	input <- lost + 2
	close(input)
	if item, ok := <-sub; ok {
		t.Fatalf("got %v after item %d was lost", item, lost)
	}
}
