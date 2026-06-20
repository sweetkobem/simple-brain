#!/bin/bash
set -e

# ============================================================
#  Brain Installer
#  Usage: ./install.sh
# ============================================================

GREEN='\033[0;32m'
RED='\033[0;31m'
YELLOW='\033[1;33m'
CYAN='\033[0;36m'
NC='\033[0m'

info()  { echo -e "${GREEN} $1${NC}"; }
warn()  { echo -e "${YELLOW}  $1${NC}"; }
error() { echo -e "${RED} $1${NC}"; exit 1; }
step()  { echo -e "${CYAN}  $1${NC}"; }

echo ""
echo "Brain Installer"
echo "   Hybrid Search (BM25 + TF-IDF + Trigram + Vector) — no Docker, no paid API keys"
echo "============================================================"
echo ""

# ---- Detect OS + Arch -------------------------------------------------------
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m)
case "$ARCH" in
  x86_64)          ARCH="amd64" ;;
  aarch64|arm64)   ARCH="arm64" ;;
  *)               error "Unsupported architecture: $ARCH" ;;
esac

# ---- Install Go if missing --------------------------------------------------
install_go() {
  step "Installing Go (latest stable)..."

  # Fetch latest stable Go version from official API
  GO_LATEST=$(curl -fsSL "https://go.dev/VERSION?m=text" 2>/dev/null | head -1)
  if [ -z "$GO_LATEST" ]; then
    GO_LATEST="go1.22.5"
    warn "Could not fetch latest Go version — defaulting to $GO_LATEST"
  fi
  GO_INSTALL_VERSION="${GO_LATEST#go}"  # strip "go" prefix → e.g. 1.22.5

  if [ "$OS" = "darwin" ]; then
    if command -v brew &>/dev/null; then
      step "Installing Go via Homebrew..."
      brew install go
    else
      PKG="${GO_LATEST}.darwin-${ARCH}.pkg"
      step "Downloading $PKG..."
      curl -fsSL "https://go.dev/dl/${PKG}" -o "/tmp/${PKG}"
      step "Installing package (may prompt for password)..."
      sudo installer -pkg "/tmp/${PKG}" -target /
      rm -f "/tmp/${PKG}"
    fi

    # Ensure Go is on PATH
    if ! command -v go &>/dev/null; then
      export PATH=$PATH:/usr/local/go/bin
    fi

  elif [ "$OS" = "linux" ]; then
    TARBALL="${GO_LATEST}.linux-${ARCH}.tar.gz"
    step "Downloading $TARBALL..."
    curl -fsSL "https://go.dev/dl/${TARBALL}" -o "/tmp/${TARBALL}"
    step "Installing to /usr/local/go (may prompt for password)..."
    sudo rm -rf /usr/local/go
    sudo tar -C /usr/local -xzf "/tmp/${TARBALL}"
    rm -f "/tmp/${TARBALL}"

    # Add to PATH for this session
    export PATH=$PATH:/usr/local/go/bin

    # Persist to shell profile
    for RC in "$HOME/.zshrc" "$HOME/.bashrc" "$HOME/.profile"; do
      if [ -f "$RC" ] && ! grep -q '/usr/local/go/bin' "$RC"; then
        echo 'export PATH=$PATH:/usr/local/go/bin' >> "$RC"
        info "Go PATH added to $RC"
        break
      fi
    done
  else
    error "Unsupported OS: $OS. Install Go manually from https://go.dev/dl"
  fi

  info "Go $GO_INSTALL_VERSION installed"
}

# ---- Install Ollama (optional, for vector/semantic search) -----------------
install_ollama() {
  step "Installing Ollama..."

  if [ "$OS" = "darwin" ]; then
    if command -v brew &>/dev/null; then
      brew install --cask ollama
    else
      OLLAMA_DMG="/tmp/Ollama-darwin.dmg"
      step "Downloading Ollama.dmg..."
      curl -fsSL "https://github.com/ollama/ollama/releases/latest/download/Ollama-darwin.dmg" -o "$OLLAMA_DMG"
      step "Mounting disk image..."
      hdiutil attach "$OLLAMA_DMG" -nobrowse -quiet
      step "Copying Ollama.app to /Applications (may prompt for password)..."
      cp -R "/Volumes/Ollama/Ollama.app" /Applications/
      hdiutil detach "/Volumes/Ollama" -quiet 2>/dev/null || true
      rm -f "$OLLAMA_DMG"
      # Symlink CLI so 'ollama' works in terminal
      sudo ln -sf /Applications/Ollama.app/Contents/MacOS/ollama /usr/local/bin/ollama 2>/dev/null || true
    fi

  elif [ "$OS" = "linux" ]; then
    step "Installing Ollama via official script..."
    curl -fsSL https://ollama.com/install.sh | sh

  else
    warn "Cannot auto-install Ollama on $OS — install manually: https://ollama.com"
    return 1
  fi

  info "Ollama installed"
}

pull_model() {
  local MODEL="nomic-embed-text"
  step "Checking embedding model ($MODEL)..."

  # Start Ollama server in background if not reachable
  STARTED_OLLAMA=false
  if ! curl -sf http://localhost:11434/api/tags &>/dev/null; then
    step "Starting Ollama server..."
    ollama serve &>/dev/null &
    OLLAMA_BG_PID=$!
    STARTED_OLLAMA=true
    # Wait up to 8s for server to be ready
    for i in $(seq 1 8); do
      sleep 1
      curl -sf http://localhost:11434/api/tags &>/dev/null && break
    done
  fi

  if ollama list 2>/dev/null | grep -q "$MODEL"; then
    info "Model $MODEL already downloaded"
  else
    step "Pulling $MODEL (~275 MB, one-time download)..."
    ollama pull "$MODEL"
    info "Model $MODEL ready"
  fi

  # Stop background server if we started it
  if [ "$STARTED_OLLAMA" = "true" ]; then
    kill "$OLLAMA_BG_PID" 2>/dev/null || true
  fi
}

# ---- Check Go ---------------------------------------------------------------
step "Checking Go installation..."
if ! command -v go &>/dev/null; then
  warn "Go not found — installing automatically..."
  install_go
fi

GO_VERSION=$(go version | awk '{print $3}' | sed 's/go//')
REQUIRED="1.22"
if [ "$(printf '%s\n' "$REQUIRED" "$GO_VERSION" | sort -V | head -n1)" != "$REQUIRED" ]; then
  warn "Go $REQUIRED+ required, found $GO_VERSION — upgrading..."
  install_go
fi
info "Go $GO_VERSION found"

# ---- Project paths (set early — used by Ollama config and CLAUDE.md sections) --
BRAIN_PATH="$(pwd)/brain"
CONFIG_PATH="$(pwd)/config.yaml"
PROJECT_ROOT="$(cd .. && pwd)"

# ---- Build ------------------------------------------------------------------
echo ""
step "Building brain binary..."
go mod tidy
go build -ldflags="-s -w" -o brain .
info "Binary built: ./brain"

# ---- Ollama (optional) ------------------------------------------------------
echo ""
step "Checking Ollama (optional — enables vector/semantic search)..."

OLLAMA_READY=false

if command -v ollama &>/dev/null; then
  OLLAMA_VERSION=$(ollama --version 2>/dev/null | head -1)
  info "Ollama already installed: $OLLAMA_VERSION"
  OLLAMA_READY=true
else
  echo ""
  echo "   Ollama adds vector/semantic search on top of BM25+TF-IDF+Trigram."
  echo "   It runs 100% locally — free, no API key needed."
  echo "   Model: nomic-embed-text (~275 MB, downloaded once)"
  echo ""
  read -r -p "   Install Ollama now? [Y/n] " REPLY_OLLAMA
  REPLY_OLLAMA="${REPLY_OLLAMA:-Y}"
  if [[ "$REPLY_OLLAMA" =~ ^[Yy]$ ]]; then
    install_ollama && OLLAMA_READY=true || warn "Ollama install failed — you can install later from https://ollama.com"
  else
    warn "Skipping Ollama — brain will use BM25+TF-IDF+Trigram only (still great)"
  fi
fi

EPISODE_LLM_READY=false

if [ "$OLLAMA_READY" = "true" ]; then
  pull_model

  # Enable vector in config.yaml
  if grep -q "enabled: false" "$CONFIG_PATH" 2>/dev/null; then
    sed -i.bak 's/enabled: false/enabled: true/' "$CONFIG_PATH"
    rm -f "${CONFIG_PATH}.bak"
    info "Vector search enabled in config.yaml"
  else
    info "Vector search already enabled in config.yaml"
  fi

  # ---- qwen3:8b for LLM episode detection (optional) ----------------------
  echo ""
  step "Checking LLM episode detection (optional — upgrades auto-episode accuracy)..."
  echo ""
  echo "   Brain can auto-detect episodes (bugs, decisions, discoveries) from"
  echo "   your memories using regex. Upgrading to qwen3:8b gives:"
  echo "     • Better accuracy on edge cases regex misses"
  echo "     • Automatic entity extraction (table names, services, tools)"
  echo "   Model: qwen3:8b (~5.2 GB, runs locally via Ollama)"
  echo ""

  if ollama list 2>/dev/null | grep -q "qwen3:8b"; then
    info "qwen3:8b already downloaded"
    EPISODE_LLM_READY=true
  else
    read -r -p "   Install qwen3:8b for LLM episode detection? [y/N] " REPLY_PHI3
    REPLY_PHI3="${REPLY_PHI3:-N}"
    if [[ "$REPLY_PHI3" =~ ^[Yy]$ ]]; then
      step "Pulling qwen3:8b (~5.2 GB)..."
      ollama pull qwen3:8b && EPISODE_LLM_READY=true || warn "qwen3:8b pull failed — episode detection will use regex only"
    else
      warn "Skipping qwen3:8b — episode detection will use regex patterns only"
    fi
  fi

  # Enable regex+llm in config.yaml if qwen3:8b is ready
  if [ "$EPISODE_LLM_READY" = "true" ]; then
    if grep -q "^# episode:" "$CONFIG_PATH" 2>/dev/null || grep -q "^#   mode:" "$CONFIG_PATH" 2>/dev/null; then
      # Uncomment the episode block
      sed -i.bak \
        -e 's/^# episode:/episode:/' \
        -e 's/^#   mode: "regex+llm"/  mode: "regex+llm"/' \
        -e 's/^#   model: "qwen3:8b"/  model: "qwen3:8b"/' \
        -e 's/^#   ollama_url:/  ollama_url:/' \
        "$CONFIG_PATH"
      rm -f "${CONFIG_PATH}.bak"
      info "Episode LLM detection enabled in config.yaml (mode: regex+llm)"
    else
      info "Episode config already present in config.yaml"
    fi
  fi
fi

# ---- Project .mcp.json ------------------------------------------------------
echo ""
step "Setting up Claude Code MCP config (.mcp.json)..."

MCP_JSON="$PROJECT_ROOT/.mcp.json"

if [ -f "$MCP_JSON" ]; then
  if grep -q '"brain"' "$MCP_JSON" 2>/dev/null; then
    warn ".mcp.json already has brain entry — skipping"
  else
    warn "$MCP_JSON exists but has no brain entry — add manually:"
    echo ""
    echo '    "brain": {'
    echo "      \"command\": \"$BRAIN_PATH\","
    echo '      "args": ["mcp"],'
    echo '      "env": {'
    echo "        \"BRAIN_CONFIG\": \"$CONFIG_PATH\""
    echo '      }'
    echo '    }'
    echo ""
  fi
else
  cat > "$MCP_JSON" << EOF
{
  "mcpServers": {
    "brain": {
      "command": "$BRAIN_PATH",
      "args": ["mcp"],
      "env": {
        "BRAIN_CONFIG": "$CONFIG_PATH"
      }
    }
  }
}
EOF
  info "MCP config written to $MCP_JSON"
fi

# ---- CLAUDE.md setup --------------------------------------------------------
echo ""
step "Setting up CLAUDE.md brain rules..."

CLAUDE_DIR="$PROJECT_ROOT/.claude"
CLAUDE_MD="$CLAUDE_DIR/CLAUDE.md"

mkdir -p "$CLAUDE_DIR"

BRAIN_RULES='
# Brain Rules

## On EVERY session start:
- Call brain_status to check memory is available
- Call recall() with context of what user is working on

## During conversation:
- Call recall() before answering factual, technical, or research questions
- SKIP recall() for: simple edits, formatting, status checks, short commands, code fixes where context is already clear
- If user shares a preference → call remember()
- If user makes a decision → call remember()
- If you learn something new about the project → call remember()
- If user fixes a bug → call remember() with what the bug was and fix

## Learn from experience automatically:
- When I solve a hard problem → remember the approach and why it worked
- When I make a mistake and correct it → remember what was wrong and the fix
- When I discover something non-obvious about the codebase → remember it
- When a pattern or technique works well → remember it for future use
- When something fails (broken URL, wrong config, bad assumption) → remember the root cause and fix
- When I find a better way to do something → remember it and why it is better
- Tag these memories with "experience" and "lesson" for easy recall later

## On session end (when user says bye/done/exit):
- Summarize what was learned this session
- Call remember() for each important thing
'

if [ -f "$CLAUDE_MD" ]; then
  if grep -q "brain_status\|recall()" "$CLAUDE_MD" 2>/dev/null; then
    warn "CLAUDE.md already has brain rules — skipping"
  else
    echo ""
    echo "   An existing CLAUDE.md was found at $CLAUDE_MD"
    echo "   Brain needs to add its usage rules to this file."
    echo "   Your existing content will NOT be removed — rules are appended at the end."
    echo ""
    read -r -p "   Append brain rules to existing CLAUDE.md? [Y/n] " REPLY_CLAUDE
    REPLY_CLAUDE="${REPLY_CLAUDE:-Y}"
    if [[ "$REPLY_CLAUDE" =~ ^[Yy]$ ]]; then
      echo "$BRAIN_RULES" >> "$CLAUDE_MD"
      info "Brain rules appended to $CLAUDE_MD"
    else
      warn "Skipping CLAUDE.md — add brain rules manually (see README.md)"
    fi
  fi
else
  echo "$BRAIN_RULES" > "$CLAUDE_MD"
  info "CLAUDE.md created at $CLAUDE_MD"
fi

# ---- Reindex existing memories (if DB exists) --------------------------------
DB_PATH="$(dirname "$CONFIG_PATH")/brain.db"
if [ -f "$DB_PATH" ]; then
  echo ""
  step "Reindexing existing memories (TF-IDF + Trigram)..."
  BRAIN_CONFIG="$CONFIG_PATH" ./brain reindex
fi

# ---- Done -------------------------------------------------------------------
echo ""
echo "============================================================"
info "Installation complete!"
echo ""
echo "NEXT STEPS:"
echo ""
echo "  1. Start the brain server (keep this running):"
echo "     cd $(pwd) && ./brain serve"
echo ""
echo "  2. Open Claude Code CLI in a new terminal:"
echo "     claude"
echo ""
echo "  3. Your brain is ready! Try asking Claude:"
echo "     > Show brain status"
echo "     > Ingest this URL: https://go.dev/blog/"
echo "     > What do you know about Go concurrency?"
echo ""
echo "  4. Edit config.yaml to add your own RSS/URL sources."
echo "     Then trigger jobs manually: trigger_job <name>"
echo ""
echo "  5. Run the recall quality benchmark (optional, requires brain serve running):"
echo "     ./brain benchmark --baseline    # establish baseline"
echo "     ./brain benchmark --compare     # compare after changes"
echo "     ./brain tune                    # propose better boost weights vs the benchmark"
echo ""
echo "  6. Phase 3 (opt-in, see README.md): knowledge graph, source-trust, bitemporal"
echo "     recall (?as_of=), consistency auditor, cross-encoder rerank. All off by"
echo "     default — enable per-feature in config.yaml (kg / trust / auditor / rerank)."
echo ""
echo "  7. Phase 4 (see README.md): semantic recall cache + read-time contradiction flag"
echo "     + used_count ranking are ON by default (pure-math, no LLM). Multi-hop KG"
echo "     (kg.max_hops), nightly offline_rerank, and groundedness sampler are opt-in."
echo ""
echo "  8. Phase 5 (see README.md): brain_index (self-describing map), skill layer"
echo "     (tags=[\"skill\"] + list_skills), write-time volatile-state flagging, and"
echo "     dedup sanctity (never drop a higher-trust memory). All on, no config."
echo ""
if [ "$OLLAMA_READY" = "true" ]; then
  echo "  5. Start Ollama before running brain serve:"
  echo "     ollama serve    (or open Ollama.app on macOS)"
  echo ""
  if [ "$EPISODE_LLM_READY" = "true" ]; then
    echo "  Search:  BM25 + TF-IDF + Trigram + RRF + Vector (Ollama)"
    echo "  Episode: regex+llm (qwen3:8b) — auto-detects bugs, decisions, discoveries"
  else
    echo "  Search:  BM25 + TF-IDF + Trigram + RRF + Vector (Ollama)"
    echo "  Episode: regex only — upgrade anytime with: ollama pull qwen3:8b"
    echo "           Then uncomment the episode: section in config.yaml"
  fi
else
  echo "  5. (Optional) Enable vector/semantic search later:"
  echo "     Install Ollama: https://ollama.com"
  echo "     ollama pull nomic-embed-text"
  echo "     In config.yaml set:  vector:"
  echo "                            enabled: true"
  echo ""
  echo "  Search:  BM25 + TF-IDF + Trigram + RRF"
  echo "  Episode: regex only — upgrade with Ollama + qwen3:8b (see README.md)"
fi
echo ""
