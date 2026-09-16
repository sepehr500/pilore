BIN ?= $(HOME)/.local/bin

.PHONY: build install test vet run screenshots demo

build:
	go build -trimpath -o pilore ./cmd/pilore

install:
	GOBIN=$(BIN) go install -trimpath ./cmd/pilore

test:
	go test ./...

vet:
	go vet ./... && gofmt -l . | (! grep .)

run: build
	./pilore

# README screenshots from the synthetic corpus. Requires charmbracelet/freeze:
#   go install github.com/charmbracelet/freeze@latest
screenshots:
	rm -rf /tmp/pilore-shots && PILORE_SCREENSHOT_OUT=/tmp/pilore-shots go test ./internal/tui/ -run Screenshots -count=1
	for s in browse search; do \
	  freeze --language ansi /tmp/pilore-shots/$$s.ans -o /tmp/pilore-shots/$$s.png \
	    --font.family "JetBrainsMono Nerd Font" --font.size 13 --background "#1e1e1e" \
	    --padding 20 --window=false --border.radius 8 --line-height 1.2; \
	  python3 -c "from PIL import Image; im=Image.open('/tmp/pilore-shots/$$s.png').convert('RGB'); im.resize((1800, round(im.height*1800/im.width)), Image.LANCZOS).save('assets/screenshot-$$s.png', optimize=True)"; \
	done

# README gif: scripted frames from the real model (no terminal or browser),
# rasterised with charmbracelet/freeze and assembled by ffmpeg.
#   go install github.com/charmbracelet/freeze@latest
demo:
	rm -rf /tmp/pilore-demo-frames
	PILORE_DEMO_FRAMES=/tmp/pilore-demo-frames go test ./internal/tui/ -run DemoFrames -count=1 >/dev/null
	scripts/demo-gif.sh /tmp/pilore-demo-frames assets/demo.gif
