package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const getUpdatesResp = `{
  "ok": true,
  "result": [
     {
        "update_id": 998,
        "message": {
           "chat": {
              "type": "group"
           }
        }
     },
     {
        "update_id": 999,
        "message": {
					 "text": "not starting with /start",
           "chat": {
              "type": "private"
           }
        }
     },
     {
        "update_id": 1000,
        "message": {
           "message_id": 4,
           "from": {
              "id": 313131313,
              "is_bot": false,
              "first_name": "Joe",
              "username": "joe123",
              "language_code": "en"
           },
           "chat": {
              "id": 313131313,
              "first_name": "Joe",
              "username": "joe123",
              "type": "private"
           },
           "date": 1601665548,
           "text": "/start token",
           "entities": [
              {
                 "offset": 0,
                 "length": 6,
                 "type": "bot_command"
              }
           ]
        }
     }
  ]
}`

func TestTelegram_GetUpdatesFlow(t *testing.T) {
	first := true
	ts := mockTelegramServer(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.String(), "sendMessage") {
			// respond normally to processUpdates attempt to send message back to user
			_, _ = w.Write([]byte("{}"))
			return
		}
		// responses to get updates calls to API
		if first {
			assert.Empty(t, r.URL.Query().Get("offset"))
			first = false
		} else {
			assert.Equal(t, "1001", r.URL.Query().Get("offset"))
		}
		_, _ = w.Write([]byte(getUpdatesResp))
	})
	defer ts.Close()
	tb, err := NewTelegram(TelegramParams{
		Token:     "xxxsupersecretxxx",
		apiPrefix: ts.URL + "/",
	})
	require.NoError(t, err)

	// send request with no offset
	upd, err := tb.getUpdates(context.Background())
	require.NoError(t, err)

	assert.Len(t, upd.Result, 3)
	assert.Equal(t, 1001, tb.updateOffset)
	assert.Equal(t, "/start token", upd.Result[len(upd.Result)-1].Message.Text)

	tb.AddToken("token", "user", "site", time.Now().Add(time.Minute))
	_, _, err = tb.CheckToken("token", "user")
	require.Error(t, err)
	tb.processUpdates(context.Background(), upd)
	tgID, site, err := tb.CheckToken("token", "user")
	require.NoError(t, err)
	assert.Equal(t, "313131313", tgID)
	assert.Equal(t, "site", site)

	// send request with offset
	_, err = tb.getUpdates(context.Background())
	require.NoError(t, err)
}

func TestTelegram_ProcessUpdateFlow(t *testing.T) {
	ts := mockTelegramServer(func(w http.ResponseWriter, _ *http.Request) {
		// respond normally to processUpdates attempt to send message back to user
		_, _ = w.Write([]byte("{}"))
	})
	defer ts.Close()
	tb, err := NewTelegram(TelegramParams{
		Token:     "xxxsupersecretxxx",
		apiPrefix: ts.URL + "/",
	})
	require.NoError(t, err)

	tb.AddToken("token", "user", "site", time.Now().Add(time.Minute))
	tb.AddToken("expired token", "user", "site", time.Now().Add(-time.Minute))
	assert.Len(t, tb.requests.data, 2)
	_, _, err = tb.CheckToken("token", "user")
	require.Error(t, err)
	require.NoError(t, tb.ProcessUpdate(context.Background(), getUpdatesResp))
	assert.Len(t, tb.requests.data, 1, "expired token was cleaned up")
	tgID, site, err := tb.CheckToken("token", "user")
	require.NoError(t, err)
	assert.Empty(t, tb.requests.data, "token is deleted after successful check")
	assert.Equal(t, "313131313", tgID)
	assert.Equal(t, "site", site)

	tb.AddToken("expired token", "user", "site", time.Now().Add(-time.Minute))
	assert.Len(t, tb.requests.data, 1)
	require.EqualError(t, tb.ProcessUpdate(context.Background(), ""), "failed to decode provided telegram update: unexpected end of JSON input")
	assert.Empty(t, tb.requests.data, "expired token should be cleaned up despite the error")
}

func TestTelegram_ProcessUpdateReplies(t *testing.T) {
	update := func(chatID string) string {
		return `{"result":[{"update_id":1000,"message":{"chat":{"id":` + chatID +
			`,"first_name":"Joe","type":"private"},"text":"/start token"}}]}`
	}
	tbl := []struct {
		name      string
		chatID    string
		expires   time.Duration
		wantReply string
		wantErr   string
	}{
		{name: "pending request", chatID: "313131313", expires: time.Minute, wantReply: "ok"},
		{name: "expired request", chatID: "313131313", expires: -time.Minute, wantReply: "error", wantErr: "request is not found"},
		{name: "chat id wider than 32 bits", chatID: "9007199254740001", expires: time.Minute, wantReply: "ok"},
		{name: "negative chat id wider than 32 bits", chatID: "-1009007199254740", expires: time.Minute, wantReply: "ok"},
	}
	for _, tt := range tbl {
		t.Run(tt.name, func(t *testing.T) {
			var mu sync.Mutex
			var replies, chatIDs []string
			ts := mockTelegramServer(func(w http.ResponseWriter, r *http.Request) {
				var msg telegramMsg
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&msg))
				mu.Lock()
				replies = append(replies, msg.Text)
				chatIDs = append(chatIDs, r.URL.Query().Get("chat_id"))
				mu.Unlock()
				_, _ = w.Write([]byte(sendMessageResp))
			})
			defer ts.Close()
			tb, err := NewTelegram(TelegramParams{Token: "xxxsupersecretxxx", ErrorMsg: "error", SuccessMsg: "ok", apiPrefix: ts.URL + "/"})
			require.NoError(t, err)

			tb.AddToken("token", "user", "site", time.Now().Add(tt.expires))
			require.NoError(t, tb.ProcessUpdate(context.Background(), update(tt.chatID)))
			mu.Lock()
			assert.Equal(t, []string{tt.wantReply}, replies)
			assert.Equal(t, []string{tt.chatID}, chatIDs)
			mu.Unlock()

			tgID, _, err := tb.CheckToken("token", "user")
			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.chatID, tgID)
		})
	}
}

func TestTelegram_ProcessUpdateIgnoresOtherMessages(t *testing.T) {
	ts := mockTelegramServer(func(_ http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s", r.URL)
	})
	defer ts.Close()
	tb, err := NewTelegram(TelegramParams{Token: "xxxsupersecretxxx", ErrorMsg: "error", SuccessMsg: "ok", apiPrefix: ts.URL + "/"})
	require.NoError(t, err)
	tb.AddToken("token", "user", "site", time.Now().Add(time.Minute))

	for _, message := range []string{
		`{"chat":{"id":1,"type":"group"},"text":"/start token"}`,
		`{"chat":{"id":1,"type":"private"},"text":"token"}`,
	} {
		require.NoError(t, tb.ProcessUpdate(context.Background(), `{"result":[{"update_id":1,"message":`+message+`}]}`))
		_, _, err = tb.CheckToken("token", "user")
		require.EqualError(t, err, "request is not verified yet", message)
	}
}

const sendMessageResp = `{
  "ok": true,
  "result": {
     "message_id": 100,
     "from": {
        "id": 666666666,
        "is_bot": true,
        "first_name": "Test auth bot",
        "username": "TestAuthBot"
     },
     "chat": {
        "id": 313131313,
        "first_name": "Joe",
        "username": "joe123",
        "type": "private"
     },
     "date": 1602430546,
     "text": "123"
  }
}`

func TestTelegram_SendText(t *testing.T) {
	var expectedText string
	ts := mockTelegramServer(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "123", r.URL.Query().Get("chat_id"))
		var msg telegramMsg
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&msg))
		assert.Equal(t, telegramMsg{Text: expectedText}, msg, "plain text, without parse_mode")
		_, _ = w.Write([]byte(sendMessageResp))
	})
	defer ts.Close()
	tb, err := NewTelegram(TelegramParams{
		Token:     "xxxsupersecretxxx",
		apiPrefix: ts.URL + "/",
	})
	require.NoError(t, err)

	messages := []string{"hello there", "C++ & R&D = fun", "100% sure?", "a+b=c"}
	for _, msg := range messages {
		t.Run(msg, func(t *testing.T) {
			expectedText = msg
			require.NoError(t, tb.sendText(context.Background(), 123, msg))
		})
	}
}

func TestTelegram_TokenVerification(t *testing.T) {
	ts := mockTelegramServer(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.String(), "sendMessage") {
			// respond normally to processUpdates attempt to send message back to user
			_, _ = w.Write([]byte("{}"))
			return
		}
		// responses to get updates calls to API
		_, _ = w.Write([]byte(getUpdatesResp))
	})
	defer ts.Close()

	tb, err := NewTelegram(TelegramParams{
		Token:     "good-token",
		apiPrefix: ts.URL + "/",
	})
	require.NoError(t, err)
	assert.NotNil(t, tb)
	tb.AddToken("token", "user", "site", time.Now().Add(time.Minute))
	assert.Len(t, tb.requests.data, 1)

	// wrong token
	tgID, site, err := tb.CheckToken("unknown token", "user")
	assert.Empty(t, tgID)
	assert.Empty(t, site)
	require.EqualError(t, err, "request is not found")

	// right token and user, not verified yet
	tgID, site, err = tb.CheckToken("token", "user")
	assert.Empty(t, tgID)
	assert.Empty(t, site)
	require.EqualError(t, err, "request is not verified yet")

	// confirm request
	authRequest, ok := tb.requests.data["token"]
	assert.True(t, ok)
	authRequest.confirmed = true
	authRequest.telegramID = "telegramID"
	tb.requests.data["token"] = authRequest

	// wrong user
	tgID, site, err = tb.CheckToken("token", "wrong user")
	assert.Empty(t, tgID)
	assert.Empty(t, site)
	require.EqualError(t, err, "user does not match original requester")

	// successful check
	tgID, site, err = tb.CheckToken("token", "user")
	require.NoError(t, err)
	assert.Equal(t, "telegramID", tgID)
	assert.Equal(t, "site", site)

	// expired token
	tb.AddToken("expired token", "user", "site", time.Now().Add(-time.Minute))
	tgID, site, err = tb.CheckToken("expired token", "user")
	assert.Empty(t, tgID)
	assert.Empty(t, site)
	require.EqualError(t, err, "request expired")
	assert.Empty(t, tb.requests.data)

	// expired token, cleaned up by the cleanup
	tb.apiPollInterval = time.Millisecond * 15
	tb.expiredCleanupInterval = time.Millisecond * 10
	ctx, cancel := context.WithCancel(context.Background())
	go tb.Run(ctx)
	assert.Eventually(t, func() bool {
		return tb.ProcessUpdate(ctx, "").Error() == "the Run goroutine should not be used with ProcessUpdate"
	}, time.Second*5, time.Millisecond*10, "ProcessUpdate should not work same time as Run")
	tb.AddToken("expired token", "user", "site", time.Now().Add(-time.Minute))
	assert.Eventually(t, func() bool {
		tb.requests.Lock()
		defer tb.requests.Unlock()
		return len(tb.requests.data) == 0
	}, time.Second*5, time.Millisecond*5, "expired token is cleaned up by Run")
	cancel()
	// give enough time for Run() to finish
	time.Sleep(tb.expiredCleanupInterval)
}

func TestTelegram_CheckTokenIsSingleUse(t *testing.T) {
	ts := mockTelegramServer(nil)
	defer ts.Close()
	tb, err := NewTelegram(TelegramParams{Token: "good-token", apiPrefix: ts.URL + "/"})
	require.NoError(t, err)

	for i := range 50 {
		token := fmt.Sprintf("token-%d", i)
		tb.AddToken(token, "user", "site", time.Now().Add(time.Minute))
		tb.requests.Lock()
		authRequest := tb.requests.data[token]
		authRequest.confirmed = true
		authRequest.telegramID = "telegramID"
		tb.requests.data[token] = authRequest
		tb.requests.Unlock()

		var successes atomic.Int32
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				if _, _, e := tb.CheckToken(token, "user"); e == nil {
					successes.Add(1)
				}
			})
		}
		wg.Wait()
		require.Equal(t, int32(1), successes.Load(), "one-time token should be accepted exactly once")
	}
	assert.Empty(t, tb.requests.data)
}

func TestTelegram_ConcurrentConfirmAndCheck(t *testing.T) {
	ts := mockTelegramServer(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{}`))
	})
	defer ts.Close()
	tb, err := NewTelegram(TelegramParams{Token: "good-token", apiPrefix: ts.URL + "/"})
	require.NoError(t, err)

	for i := range 30 {
		token := fmt.Sprintf("token-%d", i)
		tb.AddToken(token, "user", "site", time.Now().Add(time.Minute))

		var upd telegramUpdate
		raw := fmt.Sprintf(`{"result":[{"update_id":%d,"message":{"chat":{"id":313131313,"type":"private"},"text":"/start %s"}}]}`, i, token)
		require.NoError(t, json.Unmarshal([]byte(raw), &upd))

		var successes atomic.Int32
		var wg, updates sync.WaitGroup
		// the same update delivered twice, as it happens with duplicate update receivers
		for range 2 {
			updates.Go(func() {
				tb.processUpdates(context.Background(), &upd)
			})
		}
		updatesDone := make(chan struct{})
		wg.Go(func() {
			updates.Wait()
			close(updatesDone)
		})
		wg.Go(func() {
			for {
				select {
				case <-updatesDone:
					// last check with both updates processed, so the request is confirmed unless already used
					if _, _, e := tb.CheckToken(token, "user"); e == nil {
						successes.Add(1)
					}
					return
				default:
					if _, _, e := tb.CheckToken(token, "user"); e == nil {
						successes.Add(1)
					}
				}
			}
		})
		wg.Wait()

		require.Equal(t, int32(1), successes.Load(), "confirmed request is used once and never restored after that")
	}
}

func TestTelegram_RunSingleInstance(t *testing.T) {
	ts := mockTelegramServer(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"result":[]}`))
	})
	defer ts.Close()
	tb, err := NewTelegram(TelegramParams{Token: "good-token", apiPrefix: ts.URL + "/"})
	require.NoError(t, err)
	tb.apiPollInterval = time.Millisecond * 10
	tb.expiredCleanupInterval = time.Millisecond * 10

	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan struct{})
	go func() {
		tb.Run(ctx)
		close(first)
	}()
	require.Eventually(t, func() bool {
		err = tb.ProcessUpdate(ctx, `{"result":[]}`)
		return err != nil && strings.Contains(err.Error(), "should not be used with ProcessUpdate")
	}, time.Second, time.Millisecond*10, "Run should be marked as running")

	second := make(chan struct{})
	go func() {
		tb.Run(ctx)
		close(second)
	}()
	select {
	case <-second:
	case <-time.After(time.Second):
		t.Fatal("second Run call should return instead of starting another updates processor")
	}

	cancel()
	select {
	case <-first:
	case <-time.After(time.Second):
		t.Fatal("Run should return on context cancellation")
	}

	// with Run stopped, ProcessUpdate is allowed again
	require.NoError(t, tb.ProcessUpdate(context.Background(), `{"result":[]}`))
}
