# Disposable SSH target for trying Jumpdeck. User dev / password dev.
FROM alpine:3.22
ARG TMUX=1
RUN apk add --no-cache openssh bash zsh fish vim htop ncurses-terminfo \
    && if [ "$TMUX" = 1 ]; then apk add --no-cache tmux; fi \
    && ssh-keygen -A \
    && adduser -D -s /bin/bash dev && echo dev:dev | chpasswd \
    && printf 'PasswordAuthentication yes\nAllowTcpForwarding yes\n' >> /etc/ssh/sshd_config
EXPOSE 22
CMD ["/usr/sbin/sshd", "-D", "-e"]
