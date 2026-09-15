package backup

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"

	"filippo.io/age"
	"github.com/klauspost/compress/zstd"
)

// Encode writes a zstd frame, optionally wrapped in age encryption. It does not
// close either argument. Cancellation is checked between reads and writes.
func Encode(ctx context.Context, dst io.Writer, src io.Reader, recipients []age.Recipient) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var encrypted io.WriteCloser
	out := io.Writer(contextWriter{ctx, dst})
	if len(recipients) > 0 {
		var err error
		encrypted, err = age.Encrypt(out, recipients...)
		if err != nil {
			return fmt.Errorf("encrypt blob: %w", err)
		}
		out = encrypted
	}
	zw, err := zstd.NewWriter(out, zstd.WithEncoderConcurrency(1))
	if err != nil {
		return fmt.Errorf("create zstd encoder: %w", err)
	}
	_, copyErr := io.Copy(zw, contextReader{ctx, src})
	closeErr := zw.Close()
	if copyErr != nil {
		return fmt.Errorf("compress blob: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("finish zstd frame: %w", closeErr)
	}
	if encrypted != nil {
		if err := encrypted.Close(); err != nil {
			return fmt.Errorf("finish age payload: %w", err)
		}
	}
	return ctx.Err()
}

// Decode sniffs age or zstd headers and writes plaintext. Identities are needed
// only for encrypted blobs; mixed destinations are supported. Neither argument
// is closed. Callers should enforce their expected plaintext size with a writer.
func Decode(ctx context.Context, dst io.Writer, src io.Reader, identities []age.Identity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	br := bufio.NewReader(contextReader{ctx, src})
	header, err := br.Peek(4)
	if err != nil {
		return fmt.Errorf("read blob header: %w", err)
	}
	var compressed io.Reader = br
	if bytes.Equal(header, []byte("age-")) {
		compressed, err = age.Decrypt(br, identities...)
		if err != nil {
			return fmt.Errorf("decrypt blob: %w", err)
		}
	} else if !bytes.Equal(header, []byte{0x28, 0xb5, 0x2f, 0xfd}) {
		return fmt.Errorf("unrecognized blob encoding")
	}
	zr, err := zstd.NewReader(compressed, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(256<<20))
	if err != nil {
		return fmt.Errorf("create zstd decoder: %w", err)
	}
	defer zr.Close()
	if _, err := io.Copy(contextWriter{ctx, dst}, zr); err != nil {
		return fmt.Errorf("decode blob: %w", err)
	}
	return ctx.Err()
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}

type contextWriter struct {
	ctx context.Context
	w   io.Writer
}

func (w contextWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	return w.w.Write(p)
}

func encoding(recipients []age.Recipient) string {
	if len(recipients) > 0 {
		return "zstd+age"
	}
	return "zstd"
}
