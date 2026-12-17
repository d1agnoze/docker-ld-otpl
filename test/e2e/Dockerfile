# Image with the E2E tools: `sink` (OTLP receiver with /stats) and `loadgen`.
ARG GO_VERSION=1.27

FROM golang:${GO_VERSION}-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/sink ./test/e2e/sink \
 && CGO_ENABLED=0 go build -trimpath -o /out/loadgen ./test/e2e/loadgen

FROM scratch
COPY --from=build /out/sink /out/loadgen /usr/bin/
