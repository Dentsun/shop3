FROM golang:1.25.4-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/shop3 ./cmd/shop3

FROM alpine:3.22.2
RUN adduser -D -u 10001 shop3
COPY --from=build /out/shop3 /usr/local/bin/shop3
USER shop3
EXPOSE 8082
ENTRYPOINT ["shop3"]
