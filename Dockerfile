FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY *.go chat-policy.md SOUL.md schema.sql session.js workspace.js agent.js nas.html nas.js brand-icon.ico brand-icon*.png ./
COPY internal/projector ./internal/projector
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /hhc-ai-api .
FROM python:3.12-slim-bookworm@sha256:44cf1793efa7c7a476bb0f2cff81443f4a072c90c1cb127e2924933daa3e8c64
RUN apt-get -o APT::Update::Error-Mode=any update && DEBIAN_FRONTEND=noninteractive apt-get upgrade -y --no-install-recommends && rm -rf /var/lib/apt/lists/*
WORKDIR /worker
COPY documents/requirements.txt .
RUN pip install --no-cache-dir --only-binary=:all: -r requirements.txt
COPY documents/convert.py documents/weekly_snapshot.py documents/serve.py ./
COPY --from=build /hhc-ai-api /hhc-ai-api
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/hhc-ai-api"]
