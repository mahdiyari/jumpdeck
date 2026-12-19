# Disposable SSH target for trying Jumpdeck. User dev / password dev; sudo asks for that password (SUDO=nopasswd: never).
FROM alpine:3.22
ARG TMUX=1
ARG SUDO=password
RUN apk add --no-cache openssh bash zsh fish vim htop ncurses-terminfo sudo \
    && if [ "$TMUX" = 1 ]; then apk add --no-cache tmux; fi \
    && if [ "$SUDO" = nopasswd ]; then echo 'dev ALL=(ALL) NOPASSWD: ALL'; else echo 'dev ALL=(ALL) ALL'; fi > /etc/sudoers.d/dev \
    && ssh-keygen -A \
    && adduser -D -s /bin/bash dev && echo dev:dev | chpasswd \
    && printf 'PasswordAuthentication yes\n' >> /etc/ssh/sshd_config
EXPOSE 22
CMD ["/usr/sbin/sshd", "-D", "-e", "-o", "AllowTcpForwarding=yes"]
