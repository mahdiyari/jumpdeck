# jumpdeck

ssh but in a browser tab. i got tired of typing `ssh`.

![six panes: terminals, files and graphs from four servers](docs/tiling.png)

## install

put this in a `compose.yaml`:

```yaml
services:
  jumpdeck:
    image: ghcr.io/mahdiyari/jumpdeck
    restart: unless-stopped
    ports:
      - "8080:8080"
    volumes:
      - jumpdeck-data:/data

volumes:
  jumpdeck-data:
```

```sh
docker compose up -d
docker compose logs   # has your setup code
```

go to `http://your-server:8080`. paste the code. pick a password. done.

server on the public internet? do [https](MANUAL.md#https) first. it's a different file to paste, same effort.

making a file is too much? ok:

```sh
docker run -d --name jumpdeck --restart unless-stopped \
  -p 8080:8080 -v jumpdeck-data:/data ghcr.io/mahdiyari/jumpdeck
docker logs jumpdeck
```

## updates

often. click the button.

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

secrets are encrypted. at home, plain http is probably fine. anywhere else, [https](MANUAL.md#https). pick whichever way is the least typing. the boring details are [here](SECURITY.md).

## don't

forget the password. there's no reset.

## made with

- go. the server. one file
- svelte and typescript. the part you look at
- rust. half a megabyte that keeps your shells alive
- sqlite. so there's no database to set up

xterm.js does the terminals and codemirror does the editor. i wasn't going to write those.

## docs

ugh. [fine](MANUAL.md).

## license

[apache 2.0](LICENSE). do whatever, just keep the credit. i'm not reading it either.

## screenshots

there's one at the top. fine, a few more.

![overview of six servers with cpu, memory, disk and load](docs/overview.png)

it does wallpapers. most important feature.

![the same overview over an anime wallpaper](docs/wallpaper.webp)

adding a server. fill this in once, never again.

![add host form](docs/add-host.webp)
