#!/usr/bin/env bash
set -euo pipefail

SERVICE_NAME="softrains-servo-rpc.service"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
PROJECT_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"
SERVICE_SRC="${SCRIPT_DIR}/${SERVICE_NAME}"
SERVICE_DEST="/etc/systemd/system/${SERVICE_NAME}"
ENV_FILE="/etc/default/softrains-servo-rpc"

if [[ ! -f "${SERVICE_SRC}" ]]; then
    echo "Error: ${SERVICE_SRC} not found." >&2
    exit 1
fi

if [[ ! -x "${PROJECT_DIR}/bin/gimbalrpc-arm64" ]]; then
    echo "Binary ${PROJECT_DIR}/bin/gimbalrpc-arm64 not found; building..."
    export PATH="${PATH}:/usr/local/go/bin"
    (cd "${PROJECT_DIR}" && make build)
fi

if [[ ! -f "${ENV_FILE}" ]]; then
    echo "Creating ${ENV_FILE} for environment variables (e.g., SOFTRAINS_SKILL_TOKEN)..."
    sudo tee "${ENV_FILE}" > /dev/null <<'EOF'
# Environment variables for softrains-servo-rpc.service
# SOFTRAINS_SKILL_TOKEN=your_secret_token_here
EOF
    sudo chmod 600 "${ENV_FILE}"
fi

echo "Installing ${SERVICE_NAME} to ${SERVICE_DEST}..."
sudo sed "s|/home/bigjim/softrains-aivision/softrains-servo-rpc|${PROJECT_DIR}|g" "${SERVICE_SRC}" | sudo tee "${SERVICE_DEST}" > /dev/null
sudo chmod 644 "${SERVICE_DEST}"

echo "Reloading systemd daemon and enabling ${SERVICE_NAME}..."
sudo systemctl daemon-reload
sudo systemctl enable "${SERVICE_NAME}"
sudo systemctl restart "${SERVICE_NAME}"

echo "Service installed and started. Checking status:"
sudo systemctl status "${SERVICE_NAME}" --no-pager
