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

# README gif. Requires vhs (+ ttyd, ffmpeg, chromium) and pilore on PATH:
#   go install github.com/charmbracelet/vhs@latest
demo: install
	rm -rf /tmp/pilore-demo && mkdir -p /tmp/pilore-demo/config/pilore /tmp/pilore-demo/data
	PILORE_CORPUS_OUT=/tmp/pilore-demo go test ./internal/tui/ -run DemoCorpus -count=1 >/dev/null
	printf 'sessions_dir = "/tmp/pilore-demo/sessions"\nanimations = true\n' > /tmp/pilore-demo/config/pilore/config.toml
	PILORE_DEMO=/tmp/pilore-demo vhs demo/pilore.tape
