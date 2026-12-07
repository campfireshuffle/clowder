# Open a web app on another machine

This example uses two machines in one group, `laptop-a` and `laptop-b`. A dev server runs on laptop-a, and laptop-b opens it in a browser.

## 1. Share the port on laptop-a

```sh
clowder share web 3000
```

The server can keep listening on 127.0.0.1 only; clowder reaches it locally.

## 2. Connect from laptop-b

```sh
clowder connect laptop-a/web 3000
# laptop-a/web is on 127.0.0.1:3000.
```

Open http://127.0.0.1:3000. WebSockets and long-lived connections pass through. The port stays the same across restarts, so bookmarks keep working.

Share as many apps as you like, one name each: `clowder share api 8080`, `clowder share db 5432`.
