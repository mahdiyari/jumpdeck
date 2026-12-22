# Shop API

Serves the shop at `hermes.lan`. Restart it with `sudo systemctl restart shop-api`.

| Path            | Returns       |
|-----------------|---------------|
| `/products`     | all products  |
| `/products/ID`  | one product   |
| `/cart`         | the cart      |
| `/checkout`     | order result  |
| `/health`       | health check  |
