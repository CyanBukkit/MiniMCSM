package main

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"gitee.com/cyanbukkit/minimcsm/internal/protocol"
)

func TestParseBatchInterval(t *testing.T) {
	for _, value := range []string{"", " ", "90", " 90 "} {
		got, err := parseBatchInterval(value)
		if err != nil || got != 90*time.Second {
			t.Fatalf("%q: got %v, %v", value, got, err)
		}
	}
	for _, value := range []string{"0", "120", "2147483"} {
		if _, err := parseBatchInterval(value); err != nil {
			t.Fatal(err)
		}
	}
	for _, value := range []string{"-1", "1.5", "abc", "2147484", "999999999999999999999999"} {
		if _, err := parseBatchInterval(value); err == nil {
			t.Fatalf("%q should fail", value)
		}
	}
}

func TestParseBatchNames(t *testing.T) {
	got, err := parseBatchNames("b, a,c")
	if err != nil || !reflect.DeepEqual(got, []string{"b", "a", "c"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	for _, value := range []string{"", "a,", "a,a", "a,../../bad", "a;echo bad"} {
		if _, err := parseBatchNames(value); err == nil {
			t.Fatalf("%q should fail", value)
		}
	}
}

func TestBatchRequestsOrderAndInterval(t *testing.T) {
	for _, kind := range []string{protocol.KindStart, protocol.KindStop} {
		t.Run(kind, func(t *testing.T) {
			var events []string
			req := protocol.Request{Kind: kind, Force: true, StopCommand: "stop"}
			resp := runBatchRequests(req, []string{"b", "a", "c"}, 120*time.Second,
				func(item protocol.Request) (*protocol.Response, error) {
					if item.Kind != kind || !item.Force || item.StopCommand != "stop" {
						t.Fatalf("lost request fields: %+v", item)
					}
					events = append(events, item.Name+":complete")
					return &protocol.Response{OK: true}, nil
				}, func(delay time.Duration) {
					if delay != 120*time.Second {
						t.Fatalf("unexpected interval: %v", delay)
					}
					events = append(events, "wait")
				})
			want := []string{"b:complete", "wait", "a:complete", "wait", "c:complete"}
			if !resp.OK || !reflect.DeepEqual(events, want) || len(resp.Results) != 3 {
				t.Fatalf("unexpected response/order: %+v, %v", resp, events)
			}
		})
	}
}

func TestBatchRequestsContinuesAfterFailure(t *testing.T) {
	calls, waits := 0, 0
	resp := runBatchRequests(protocol.Request{Kind: protocol.KindStart}, []string{"a", "b", "c"}, 90*time.Second,
		func(req protocol.Request) (*protocol.Response, error) {
			calls++
			switch req.Name {
			case "a":
				return nil, fmt.Errorf("connection failed")
			case "b":
				return &protocol.Response{OK: false, Error: "already running"}, nil
			default:
				return &protocol.Response{OK: true}, nil
			}
		}, func(time.Duration) { waits++ })
	if resp.OK || calls != 3 || waits != 2 || resp.Results[0].Error != "connection failed" || resp.Results[1].OK || !resp.Results[2].OK {
		t.Fatalf("unexpected result: %+v, calls=%d, waits=%d", resp, calls, waits)
	}
}

func TestBatchRequestsZeroInterval(t *testing.T) {
	resp := runBatchRequests(protocol.Request{Kind: protocol.KindStop}, []string{"a", "b"}, 0,
		func(protocol.Request) (*protocol.Response, error) { return &protocol.Response{OK: true}, nil },
		func(time.Duration) { t.Fatal("zero interval should not wait") })
	if !resp.OK || len(resp.Results) != 2 {
		t.Fatalf("unexpected result: %+v", resp)
	}
}
