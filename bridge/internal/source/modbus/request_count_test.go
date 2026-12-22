package modbus

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"

	"github.com/RCooLeR/jinko-exporter/bridge/internal/source"
)

func TestClientCountsCompleteFC03RequestsPerPoll(t *testing.T) {
	for _, tc := range []struct {
		name     string
		metadata bool
		first    int
	}{
		{"with firmware metadata", true, 10},
		{"without firmware metadata", false, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testModbusConfig()
			cfg.MetadataEnabled = tc.metadata
			initial := baselineMetadataTestResponses(t)
			if tc.metadata {
				initial = enabledMetadataTestResponses(t)
			}
			steady := baselineMetadataTestResponses(t)[2:]
			steady[0] = append(makeHeartbeatTestFrame(), steady[0]...)
			steady[3] = append(makeHeartbeatTestFrame(), steady[3]...)

			// The third send completes, but the R500 reply fails its RTU CRC.
			// There must be no fourth send until the next poll.
			bad := baselineMetadataTestResponses(t)[2:5]
			status := bad[2]
			status[len(status)-3] ^= 1
			refreshOuterChecksum(status)
			responses := append(initial, steady...)
			responses = append(responses, bad...)
			responses = append(responses, baselineMetadataTestResponses(t)[2:]...)
			dialer := &scriptedDialer{responses: responses}
			client, err := newClient(cfg, dialer.DialContext)
			if err != nil {
				t.Fatal(err)
			}

			for i, want := range []int{tc.first, 4, 3, 4} {
				ctx, poll := source.TrackModbusRequests(t.Context())
				if poll.Attempted || poll.Requests != 0 {
					t.Fatalf("poll %d starts with attempted=%t requests=%d", i, poll.Attempted, poll.Requests)
				}
				snapshot, err := client.Fetch(ctx)
				if i == 2 {
					if snapshot != nil || err == nil || !strings.Contains(err.Error(), "Modbus response CRC") {
						t.Fatalf("poll %d expected a rejected status reply, got %v", i, err)
					}
				} else if err != nil || snapshot == nil {
					t.Fatalf("poll %d expected a valid snapshot, got %v", i, err)
				}
				if !poll.Attempted || poll.Requests != want {
					t.Fatalf("poll %d attempted=%t requests=%d, want true/%d", i, poll.Attempted, poll.Requests, want)
				}
				if got := len(dialer.connection(i).writes); got != poll.Requests {
					t.Fatalf("poll %d recorded %d requests for %d sends", i, poll.Requests, got)
				}
			}
		})
	}
}

func TestClientTracksAttemptWithoutCompleteFC03Send(t *testing.T) {
	for _, tc := range []struct {
		name       string
		dialErr    error
		wantError  string
		wantWrites int
	}{
		{"dial failed", errors.New("offline dial failure"), "offline dial failure", 0},
		{"short write", nil, "short", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn := &memoryConn{shortWrite: true}
			dials := 0
			client, err := newClient(testModbusConfig(), func(context.Context, string, string) (net.Conn, error) {
				dials++
				if tc.dialErr != nil {
					return nil, tc.dialErr
				}
				return conn, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			ctx, poll := source.TrackModbusRequests(t.Context())
			snapshot, err := client.Fetch(ctx)
			if snapshot != nil || err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("expected %q without a snapshot, got %v", tc.wantError, err)
			}
			if !poll.Attempted || poll.Requests != 0 {
				t.Fatalf("attempted=%t requests=%d, want true/0", poll.Attempted, poll.Requests)
			}
			if dials != 1 || len(conn.writes) != tc.wantWrites {
				t.Fatalf("dials/writes = %d/%d, want 1/%d", dials, len(conn.writes), tc.wantWrites)
			}
		})
	}
}
