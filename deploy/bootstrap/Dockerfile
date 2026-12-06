FROM alpine:3.23
RUN apk add --no-cache ca-certificates curl openssh-keygen openssl python3 acl
COPY profiles.py /usr/local/share/sharp-agent/profiles.py
COPY --chmod=755 init.sh model.sh /usr/local/bin/
COPY hermes.yaml /usr/local/share/sharp-agent/hermes.yaml
