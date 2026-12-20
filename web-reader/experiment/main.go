// Command reader-experiment measures the native TL codec against synthetic
// data. No credentials, sessions, connections, or API calls to Telegram.
package main

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"slices"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
)

type fake struct {
	history tg.MessagesMessages
	file    tg.UploadFile
	calls   int
}

func (f *fake) Invoke(ctx context.Context, in bin.Encoder, out bin.Decoder) error {
	f.calls++
	var req, res bin.Buffer
	if err := in.Encode(&req); err != nil {
		return err
	}
	var answer bin.Encoder
	switch in.(type) {
	case *tg.MessagesGetHistoryRequest:
		answer = &f.history
	case *tg.UploadGetFileRequest:
		answer = &f.file
	default:
		return fmt.Errorf("unexpected RPC")
	}
	if err := answer.Encode(&res); err != nil {
		return err
	}
	return out.Decode(&res)
}

func main() {
	f := &fake{file: tg.UploadFile{Type: &tg.StorageFileUnknown{}, Bytes: make([]byte, 1<<20)}}
	peer := &tg.InputPeerChannel{ChannelID: 17}
	for i := 30; i > 0; i-- {
		f.history.Messages = append(f.history.Messages, &tg.Message{ID: i, PeerID: &tg.PeerChannel{ChannelID: 17}, Date: 100 + i, Message: "test"})
	}
	c := tg.NewClient(f)
	ctx := context.Background()
	if len(os.Args) > 1 && os.Args[1] == "cold" {
		if _, err := c.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: 30}); err != nil {
			panic(err)
		}
		return
	}
	measure := func(name string, batch int, fn func() error) {
		const n = 100
		f.calls = 0
		var times []int64
		for range n {
			start := time.Now()
			for range batch {
				if err := fn(); err != nil {
					panic(err)
				}
			}
			times = append(times, time.Since(start).Nanoseconds()/int64(batch))
		}
		slices.Sort(times)
		var mem runtime.MemStats
		runtime.ReadMemStats(&mem)
		fmt.Printf("%s n=%d rpc=%d p50=%dns p95=%dns heap=%d bytes\n", name, n, f.calls, times[49], times[94], mem.HeapAlloc)
	}
	measure("history", 200, func() error {
		res, err := c.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{Peer: peer, Limit: 30})
		if err == nil && len(res.(*tg.MessagesMessages).Messages) != 30 {
			panic("history")
		}
		return err
	})
	measure("file", 10, func() error {
		res, err := c.UploadGetFile(ctx, &tg.UploadGetFileRequest{Location: &tg.InputDocumentFileLocation{ID: 33}, Limit: 1 << 20})
		if err == nil && len(res.(*tg.UploadFile).Bytes) != 1<<20 {
			panic("file")
		}
		return err
	})
}
