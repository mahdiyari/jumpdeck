# Runs one VM; see run.sh.
FROM alpine:3.22
RUN apk add --no-cache qemu-system-x86_64 qemu-img xorriso curl python3
COPY run.sh /run.sh
ENTRYPOINT ["sh", "/run.sh"]
