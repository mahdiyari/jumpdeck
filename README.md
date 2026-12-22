# jumpdeck

ssh but in a browser tab. i got tired of typing `ssh`.

## install

```sh
git clone https://github.com/mahdiyari/jumpdeck
cd jumpdeck
docker compose -f deploy/compose.yaml up -d --build
```

go to http://localhost:8080. pick a password. done.

## updates

often. it's the one thing i'm not lazy about. `git pull`, then run the docker line again.

## what it does

- terminals. close the tab, they keep running. so you can go lie down
- tiling, so you don't have to alt-tab
- files. drag them around
- tunnels
- graphs, so you can look busy
- works on your phone, so you don't have to get up

## what it doesn't do

other users. plugins. ai. sounded like work.

more stars, maybe more features. no promises.

windows version? if enough people ask. also no promises.

## priorities

1. no bugs. bugs are work
2. fast. i hate waiting
3. simple. see 1

## is it safe

secrets are encrypted. don't put it on the internet without https. use tailscale, it's less typing.

## don't

forget the password. there's no reset.

## docs

ugh. [fine](MANUAL.md).

## license

[apache 2.0](LICENSE). do whatever, just keep the credit. i'm not reading it either.

## screenshots

later
