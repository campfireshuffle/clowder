# Open a web app on another machine

This example uses two machines in one group, `box-a` and `box-b`. A dev server runs on box-a, and box-b opens it in a browser.

## 1. Share the port on box-a

```sh
clowder share web 3000
```

The server can keep listening on 127.0.0.1 only; clowder reaches it locally.

## 2. Connect from box-b

```sh
clowder connect box-a/web 3000
# box-a/web is on 127.0.0.1:3000. Undo with clowder disconnect box-a/web.
```

Open http://127.0.0.1:3000. WebSockets and long-lived connections pass through. The port stays the same across restarts, and running `connect` again without a port keeps it, so bookmarks keep working.

Share as many apps as you like, one name each: `clowder share api 8080`, `clowder share db 5432`.
