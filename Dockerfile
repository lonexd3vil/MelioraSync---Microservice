# ---- build -----------------------------------------------------------------
FROM golang:1.27.2-bookworm AS build

WORKDIR /src
COPY go.mod ./
COPY . .

ARG VERSION=dev
ENV CGO_ENABLED=0 GOOS=linux
RUN go build -trimpath -ldflags "-s -w -X main.Version=${VERSION}" \
    -o /out/sync .

# ---- runtime ---------------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=build /out/sync /usr/local/bin/sync

ENV HOST=0.0.0.0 \
    PORT=8080 \
    ENV=production \
    SYNC_INDEX_BACKEND=d1 \
    SYNC_BODIES_BACKEND=r2 \
    R2_REGION=auto

EXPOSE 8080
USER nonroot:nonroot
ENTRYPOINT ["/usr/local/bin/sync"]
