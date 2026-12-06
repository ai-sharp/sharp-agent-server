FROM alpine:3.23
RUN apk add --no-cache bash git openssh-client-default openssh-server python3 \
    && addgroup -g 65532 workspace \
    && adduser -D -u 65532 -G workspace -s /bin/bash workspace \
    && passwd -d workspace \
    && mkdir -p /run/sshd /var/lib/sharp-sshd /workspace \
    && chown workspace:workspace /workspace
RUN for i in $(seq 0 127); do \
      addgroup -g $((20000+i)) tenant$i; \
      if [ "$i" = 0 ]; then home=/projects/default; \
      elif [ "$i" = 1 ]; then home=/projects/signup-1; \
      else home=$(printf '/projects/users/user-%03d' "$i"); fi; \
      adduser -D -H -u $((20000+i)) -G tenant$i -h "$home" -s /bin/bash tenant$i; \
      passwd -d tenant$i; \
    done
COPY sshd_config /etc/ssh/sharp_sshd_config
COPY sshd_multi_config /etc/ssh/sharp_multi_config
COPY start.sh /usr/local/bin/start-runner
EXPOSE 2222
ENTRYPOINT ["/bin/sh", "/usr/local/bin/start-runner"]
