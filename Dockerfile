FROM golang:1.26-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -o /out/hjem .

FROM alpine:3.23
RUN addgroup -S -g 10001 hjem \
    && adduser -S -D -H -u 10001 -G hjem hjem \
    && mkdir /data \
    && chmod 0700 /data \
    && chown hjem:hjem /data
COPY --from=build /out/hjem /usr/local/bin/hjem
USER hjem
WORKDIR /data
ENV HJEM_ADDR=0.0.0.0:8080 HJEM_DB=/data/hjem.db
EXPOSE 8080
ENTRYPOINT ["hjem"]
