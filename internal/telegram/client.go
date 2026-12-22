package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-wisp/internal/telegram/ntg"
	"github.com/aurimasniekis/go-wisp/internal/telegram/td"
)

// Client is what the gateway uses of the Telegram account (TDLib).
type Client interface {
	// SendText sends Markdown text to a private chat and returns the
	// message's id.
	SendText(ctx context.Context, userID int64, markdown string) (int64, error)
	// Resolve finds a user's id.
	Resolve(ctx context.Context, p Peer) (int64, error)
	CreateCall(ctx context.Context, userID int64) (int32, error)
	AcceptCall(ctx context.Context, callID int32) error
	DiscardCall(ctx context.Context, callID int32, d td.Discard) error
	SendCallSignalingData(ctx context.Context, callID int32, data []byte) error
	// Download fetches a file whole and returns its path on disk.
	Download(ctx context.Context, fileID int32) (string, error)
	// Account is the user id of wisp's own account; 0 while it isn't known.
	Account() int64
	// Message reads a message of a private chat again, as an update holds
	// it.
	Message(ctx context.Context, userID, messageID int64) (json.RawMessage, error)
	// SendVoiceNote sends an Ogg Opus file as a voice note, with plain
	// text as its caption, and returns the message's id.
	SendVoiceNote(ctx context.Context, userID int64, v td.VoiceNote, caption string) (int64, error)
	// SendFile sends a file from disk as a photo or a document, with
	// Markdown text as its caption (none when empty), and returns the
	// message's id.
	SendFile(ctx context.Context, userID int64, path string, photo bool, caption string) (int64, error)
}

// MediaEvents receive a call's media events. They must not block.
type MediaEvents struct {
	// Frames is the other side's audio: 48 kHz mono PCM.
	Frames func(pcm []int16)
	// Signal is signalling data for the other side (through TDLib).
	Signal func(data []byte)
	// State is the connection's state.
	State func(s ntg.ConnectionState)
}

// Media carries one call's audio (NTgCalls).
type Media interface {
	// Connect starts the call once TDLib says it is ready.
	Connect(r td.Ready, outgoing bool) error
	// Signal passes the other side's signalling data on.
	Signal(data []byte) error
	// Send sends one 10 ms frame of 48 kHz mono PCM.
	Send(frame []int16) error
	Close() error
}

// Calls makes the media of calls; nil turns calls off.
type Calls interface {
	Protocol() td.CallProtocol
	Open(userID int64, ev MediaEvents) (Media, error)
}

// Media's audio format.
const (
	CallRate    = 48000
	FrameLength = 10 * time.Millisecond
	FrameSize   = CallRate / 100 // samples in 10 ms
)

// tdClient is Client over TDLib.
type tdClient struct {
	c     *td.Client
	proto td.CallProtocol
}

func (t *tdClient) SendText(ctx context.Context, userID int64, markdown string) (int64, error) {
	if err := t.c.OpenPrivateChat(ctx, userID); err != nil {
		return 0, err
	}
	ft, err := t.c.ParseMarkdown(markdown)
	if err != nil {
		ft = td.Plain(markdown) // not valid MarkdownV2: send it as it is
	}
	m, err := t.c.SendText(ctx, userID, ft)
	return m.ID, err
}

func (t *tdClient) SendVoiceNote(ctx context.Context, userID int64, v td.VoiceNote, caption string) (int64, error) {
	if err := t.c.OpenPrivateChat(ctx, userID); err != nil {
		return 0, err
	}
	if caption != "" {
		ft := td.Plain(caption)
		v.Caption = &ft
	}
	m, err := t.c.SendVoiceNote(ctx, userID, v)
	return m.ID, err
}

func (t *tdClient) SendFile(ctx context.Context, userID int64, path string, photo bool, caption string) (int64, error) {
	if err := t.c.OpenPrivateChat(ctx, userID); err != nil {
		return 0, err
	}
	f := td.FileMessage{Path: path, Photo: photo}
	if caption != "" {
		ft, err := t.c.ParseMarkdown(caption)
		if err != nil {
			ft = td.Plain(caption)
		}
		f.Caption = &ft
	}
	m, err := t.c.SendFile(ctx, userID, f)
	return m.ID, err
}

func (t *tdClient) Message(ctx context.Context, userID, messageID int64) (json.RawMessage, error) {
	if err := t.c.OpenPrivateChat(ctx, userID); err != nil {
		return nil, err
	}
	return t.c.GetMessage(ctx, userID, messageID)
}

func (t *tdClient) Download(ctx context.Context, fileID int32) (string, error) {
	f, err := t.c.DownloadFile(ctx, fileID)
	if err != nil {
		return "", err
	}
	if !f.Local.Downloaded || f.Local.Path == "" {
		return "", errors.New("telegram: the download did not finish")
	}
	return f.Local.Path, nil
}

func (t *tdClient) Resolve(ctx context.Context, p Peer) (int64, error) {
	switch {
	case p.ID != 0:
		return p.ID, nil
	case p.Username != "":
		raw, err := t.c.Call(ctx, map[string]any{"@type": "searchPublicChat", "username": p.Username})
		if err != nil {
			return 0, err
		}
		var chat struct {
			Type struct {
				Type   string   `json:"@type"`
				UserID td.Int64 `json:"user_id"`
			} `json:"type"`
		}
		if err := json.Unmarshal(raw, &chat); err != nil {
			return 0, err
		}
		if chat.Type.Type != "chatTypePrivate" {
			return 0, fmt.Errorf("@%s is not a user", p.Username)
		}
		return int64(chat.Type.UserID), nil
	case p.Phone != "":
		raw, err := t.c.Call(ctx, map[string]any{"@type": "searchUserByPhoneNumber", "phone_number": p.Phone, "only_local": false})
		if err != nil {
			return 0, err
		}
		var u struct {
			ID td.Int64 `json:"id"`
		}
		if err := json.Unmarshal(raw, &u); err != nil {
			return 0, err
		}
		return int64(u.ID), nil
	}
	return 0, errors.New("an empty peer")
}

func (t *tdClient) CreateCall(ctx context.Context, userID int64) (int32, error) {
	return t.c.CreateCall(ctx, userID, t.proto, false)
}

func (t *tdClient) AcceptCall(ctx context.Context, callID int32) error {
	return t.c.AcceptCall(ctx, callID, t.proto)
}

func (t *tdClient) DiscardCall(ctx context.Context, callID int32, d td.Discard) error {
	return t.c.DiscardCall(ctx, callID, d)
}

func (t *tdClient) SendCallSignalingData(ctx context.Context, callID int32, data []byte) error {
	return t.c.SendCallSignalingData(ctx, callID, data)
}
