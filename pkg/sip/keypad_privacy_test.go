// Copyright 2026 LiveKit, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
// 	http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package sip

import (
	"context"
	"net/netip"
	"strings"
	"sync"
	"testing"

	"github.com/go-logr/logr/funcr"
	"github.com/stretchr/testify/require"

	"github.com/livekit/media-sdk/dtmf"
	"github.com/livekit/protocol/livekit"
	"github.com/livekit/protocol/logger"
	"github.com/livekit/protocol/rpc"
	lksdk "github.com/livekit/server-sdk-go/v2"
)

func TestKeypadWriterErrorsOmitSample(t *testing.T) {
	const (
		multiDigit  = "9876"
		invalidTone = "Z"
	)

	writers := []struct {
		name  string
		write func(string) error
	}{
		{
			name: "pinDTMFWriter",
			write: func(sample string) error {
				w := &pinDTMFWriter{dtmfEvents: make(chan dtmf.Event, 4), rate: 8000}
				return w.WriteSample(sample)
			},
		},
		{
			name: "inboundDTMFWriter",
			write: func(sample string) error {
				w := &inboundDTMFWriter{
					send: func(lksdk.DataPacket, ...lksdk.DataPublishOption) error { return nil },
				}
				return w.WriteSample(sample)
			},
		},
	}

	for _, tc := range writers {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.write(multiDigit)
			require.Error(t, err)
			require.NotContains(t, err.Error(), multiDigit)

			err = tc.write(invalidTone)
			require.Error(t, err)
			require.NotContains(t, err.Error(), invalidTone)
		})
	}
}

func TestPinPromptLogsOmitPin(t *testing.T) {
	const secretPin = "9876"

	cases := []struct {
		name     string
		dispatch CallDispatch
		wantOK   bool
		wantMsg  string
	}{
		{
			name: "accepted",
			dispatch: CallDispatch{
				Result: DispatchAccept,
				Room:   RoomConfig{RoomName: "synthetic-room"},
			},
			wantOK:  true,
			wantMsg: "Checking Pin for SIP call",
		},
		{
			name:     "rejected",
			dispatch: CallDispatch{Result: DispatchNoRuleReject},
			wantOK:   false,
			wantMsg:  "Rejecting call",
		},
		{
			name:     "dispatch_unavailable",
			dispatch: CallDispatch{Result: DispatchServiceUnavailable},
			wantOK:   false,
			wantMsg:  "Rejecting call, dispatch evaluation failed",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var (
				mu     sync.Mutex
				logged strings.Builder
			)
			log := logger.LogRLogger(funcr.New(func(_, args string) {
				mu.Lock()
				logged.WriteString(args)
				logged.WriteByte('\n')
				mu.Unlock()
			}, funcr.Options{}))

			c1, _ := newUDPPipe()
			mp := newTestPort(t, log, c1, &MediaOptions{
				IP: netip.MustParseAddr("127.0.0.1"),
			}, RoomSampleRate)

			room := NewRoom(log, &RoomStats{})
			require.NoError(t, room.Close())

			var gotPin string
			var gotNoPin bool
			cm := &callManager{
				handler: TestHandler{
					DispatchCallFunc: func(_ context.Context, info *CallInfo) CallDispatch {
						gotPin = info.Pin
						gotNoPin = info.NoPin
						return tc.dispatch
					},
				},
			}

			call := &inboundCall{
				cm:     cm,
				cc:     &sipInbound{},
				state:  NewCallState(nil, &livekit.SIPCallInfo{}),
				call:   &rpc.SIPCall{SipCallId: "synthetic-call"},
				media:  mp,
				lkRoom: room,
				dtmf:   make(chan dtmf.Event, 16),
			}
			call.setLog(log)
			call.done.Store(true)

			writer := &pinDTMFWriter{dtmfEvents: call.dtmf, rate: 8000}
			for _, digit := range secretPin + "#" {
				require.NoError(t, writer.WriteSample(string(digit)))
			}

			_, ok, err := call.pinPrompt(t.Context(), "synthetic-trunk")
			require.Equal(t, tc.wantOK, ok)
			if tc.wantOK {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}

			require.Equal(t, secretPin, gotPin)
			require.False(t, gotNoPin)

			mu.Lock()
			out := logged.String()
			mu.Unlock()
			require.Contains(t, out, tc.wantMsg)
			require.Contains(t, out, `"noPin"=false`)
			require.NotContains(t, out, secretPin)
			require.NotContains(t, out, `"pin"=`)
		})
	}
}
