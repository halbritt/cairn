#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_DIR="${HOME}/.local/bin"
SYSTEMD_DIR="${HOME}/.config/systemd/user"
ENABLE_TIMER=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --enable-timer)
      ENABLE_TIMER=1
      shift
      ;;
    -h|--help)
      cat <<'USAGE'
Usage: install.sh [--enable-timer]

Installs the model-ranker CLI launcher to ~/.local/bin/model-ranker and the
systemd user service/timer templates to ~/.config/systemd/user/.
Pass --enable-timer to reload systemd and enable model-ranker.timer.
USAGE
      exit 0
      ;;
    *)
      echo "Unknown option: $1" >&2
      exit 2
      ;;
  esac
done

mkdir -p "$BIN_DIR" "$SYSTEMD_DIR"

cat > "${BIN_DIR}/model-ranker" <<EOF
#!/usr/bin/env bash
set -euo pipefail
export PYTHONPATH="${SCRIPT_DIR}/src\${PYTHONPATH:+:\$PYTHONPATH}"
exec python3 -m model_ranker.cli "\$@"
EOF
chmod 0755 "${BIN_DIR}/model-ranker"

install -m 0644 "${SCRIPT_DIR}/systemd/model-ranker.service" "${SYSTEMD_DIR}/model-ranker.service"
install -m 0644 "${SCRIPT_DIR}/systemd/model-ranker.timer" "${SYSTEMD_DIR}/model-ranker.timer"

echo "Installed ${BIN_DIR}/model-ranker -> ${SCRIPT_DIR}/src"
echo "Installed ${SYSTEMD_DIR}/model-ranker.{service,timer}"

if [[ "$ENABLE_TIMER" -eq 1 ]]; then
  systemctl --user daemon-reload
  systemctl --user enable --now model-ranker.timer
  echo "Enabled model-ranker.timer"
fi
