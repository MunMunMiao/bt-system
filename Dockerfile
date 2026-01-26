# syntax=docker/dockerfile:1.7
ARG GO_VERSION=1.25.5

FROM golang:${GO_VERSION} AS build
WORKDIR /src

COPY go.mod go.sum ./
RUN go mod download

COPY . .

ENV CGO_ENABLED=0
RUN --mount=type=cache,target=/root/.cache/go-build \
    --mount=type=cache,target=/go/pkg/mod \
    go build -tags netgo,osusergo -trimpath -ldflags "-s -w" -o /out/bt-system ./cmd/bt-system
RUN cat /proc/sys/kernel/random/uuid > /out/machine-id

FROM gcr.io/distroless/base-debian12:nonroot
WORKDIR /app
COPY --from=build /out/bt-system /app/bt-system
COPY --from=build /out/machine-id /etc/machine-id
USER nonroot:nonroot
ENTRYPOINT ["/app/bt-system"]
