FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm@sha256:3b99e9aac875be108f84977411858dff8155b1ee26f154a4c025139f7b3353ff AS build
WORKDIR /build
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY *.go chat-policy.md SOUL.md schema.sql session.js workspace.js agent.js nas.html nas.js brand-icon.ico brand-icon*.png ./
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /hhc-ai-api .
FROM gcr.io/distroless/static-debian12:nonroot@sha256:f5b485ea962d9bd1186b2f6b3a061191539b905b82ec395de78cbfae51f20e35
COPY --from=build /hhc-ai-api /hhc-ai-api
USER nonroot
EXPOSE 8080
ENTRYPOINT ["/hhc-ai-api"]
