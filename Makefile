build:
	go build -ldflags="-s -w" -o brain .

run: build
	./brain serve

mcp: build
	./brain mcp

install:
	chmod +x install.sh && ./install.sh

# Quick test commands
health:
	@curl -s http://localhost:8080/health | python3 -m json.tool

stats:
	@curl -s http://localhost:8080/stats | python3 -m json.tool

jobs:
	@curl -s http://localhost:8080/jobs | python3 -m json.tool

history:
	@curl -s http://localhost:8080/history | python3 -m json.tool

# make recall Q="golang channels"
recall:
	@curl -s "http://localhost:8080/recall?q=$(Q)" | python3 -m json.tool

# make ingest URL=https://go.dev/blog/
ingest:
	@curl -s -X POST http://localhost:8080/ingest \
	  -H "Content-Type: application/json" \
	  -d '{"url":"$(URL)","depth":1}' | python3 -m json.tool

# make trigger JOB=hacker_news
trigger:
	@curl -s -X POST http://localhost:8080/jobs/trigger \
	  -H "Content-Type: application/json" \
	  -d '{"name":"$(JOB)"}' | python3 -m json.tool

clean:
	rm -f brain brain.db

.PHONY: build run mcp install health stats jobs history recall ingest trigger clean
