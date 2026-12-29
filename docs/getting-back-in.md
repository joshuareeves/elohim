# Getting back in

This page is for when the hub doesn't let you sign in: it makes you wait, you have forgotten your password, or you don't have your phone. The hub's data isn't in danger, and no account is ever locked for good.

## What do you see?

Open the hub in the browser, and go by what it says:

| What you see | What helps |
|---|---|
| "Too many attempts have failed." or "Too many codes were wrong." | [Get past a wait](#get-past-a-wait) |
| "The username or the password is wrong." | [If you have forgotten your password](#if-you-have-forgotten-your-password) |
| "Enter a code", and you don't have the phone or the app any more | [If you don't have your phone](#if-you-dont-have-your-phone) |
| "This code is wrong or was used already." | [If the app's code is refused](#if-the-apps-code-is-refused) |
| "This recovery code is wrong or was used already." | Enter another one. If you have none left, see [With one recovery code or none](#with-one-recovery-code-or-none). |
| "This hub was restored to", and a time | Sign in with the password and the authenticator that you had then: see [After a restore](backing-up-the-hub.md#after-a-restore). |
| "The hub isn't available", or no page at all | The hub may not be running: see [If the hub doesn't start](installing-the-hub.md#if-the-hub-doesnt-start). |
| "Set up this hub" | The hub has started without its data, so don't set it up: see [If the hub doesn't start](installing-the-hub.md#if-the-hub-doesnt-start). |

If you have neither your password nor your phone, see [If you have lost both](#if-you-have-lost-both).

**If you have to wait and something else is missing too,** begin with what is missing. During a wait, the hub doesn't even look at your password.

## Before you run a command

You need the machine that the hub runs on. Open a root shell there (`su -`, or `sudo -i`), and go to the hub's folder. All commands on this page are for that shell:

```sh
cd /opt/elohim-hub
```

The hub has to run, and goes on running. If Docker says that it "is not running", see [If the hub doesn't start](installing-the-hub.md#if-the-hub-doesnt-start).

The commands have `maple` in the place of your username. If you don't remember yours, this one lists the hub's users, and changes nothing:

```sh
docker compose exec elohim-hub elohim-hub login reset-password
```

## Get past a wait

**You can just wait.** The page counts down, often from only a minute: at most 15 minutes after wrong passwords, and at most an hour after wrong codes. Trying again meanwhile doesn't make it longer.

On **Your account**, only waiting helps. When you sign in, there is a faster way:

1. Have your password ready, and your phone or a recovery code. The next step only helps for 2 minutes.
2. The sign-in page says "The hub sees your address as" and an address. Put that address in the place of the one here:

   ```sh
   docker compose exec elohim-hub elohim-hub login allow 192.0.2.7
   ```

   It says "Sign-ins from 192.0.2.7 don't have to wait for the next 2 minutes."

3. Sign in right away, in the same browser. The page may still count down, but **Sign in** works.

If you have to wait again, the 2 minutes are over, or you were wrong five times. Run the command again.

**If the wrong tries weren't yours,** somebody else is trying to get in. After "Too many codes were wrong.", they may know your password: change it as soon as you're in, under **Your account**.

## If you have forgotten your password

You still need your phone, or a recovery code.

1. Make a temporary password, with your username in the place of `maple`:

   ```sh
   docker compose exec elohim-hub elohim-hub login reset-password maple
   ```

   The temporary password stands on a line of its own. The old one doesn't work any more, and you're signed out everywhere.

2. Sign in with the temporary password within an hour. Type it with its dashes.

   If you have to wait, that is still because of the wrong passwords before: a new password doesn't end a wait. [Get past it](#get-past-a-wait), and sign in with the temporary password.

3. Enter a code from your authenticator app, as always.
4. Choose a new password, and press **Save new password**. You're signed in.

**If the page says that the temporary password is wrong,** the hour may be over. Run the command again for another one.

## If you don't have your phone

This is also for a phone that works, but whose authenticator app has lost its entry for the hub.

Do you still have the recovery codes that you saved when you set up the hub? Each works once in place of a code from the app, and you need two: one to sign in, and one to set up the new phone. If your phone is only somewhere else, one is enough: just sign in with it, as in the first step below.

### With two recovery codes or more

1. Sign in with your password. At "Enter a code", press **Use a recovery code**, and enter one.
2. Open **Your account**, from the message at the top or from the menu with your name. Press **Replace the authenticator**, then **Use a recovery code**, and enter another one.
3. Scan the QR code with the app on the new phone, enter the code that the app shows, and press **Replace the authenticator**. The old phone's codes don't work any more.
4. Press **Make new recovery codes**. Wait until the app shows another code, since each works only once, and enter that. Save the new recovery codes. The old ones don't work any more.

### With one recovery code or none

This command removes your authenticator and your recovery codes.

**After it, your password alone is enough to get in, until you have set up a new authenticator.** So have the new phone ready, and sign in at once. If somebody else may know your password, do [the steps for both](#if-you-have-lost-both) instead: they change the password first.

1. Remove the old authenticator, with your username in the place of `maple`:

   ```sh
   docker compose exec elohim-hub elohim-hub login reset-second-factor maple
   ```

2. Sign in with your password right away. If you have to wait, [get past it](#get-past-a-wait).
3. Scan the QR code with the app on the new phone, enter the code that the app shows, and press **Turn on and sign in**.
4. Save the new recovery codes, and press **Continue**.

## If you have lost both

**Until you have set up a new authenticator, the password alone is enough to get in:** first the temporary one, and then your new one, however long it takes. So have the new phone ready, and go through all the steps at once.

1. Make a temporary password, and then remove the old authenticator, both with your username in the place of `maple`:

   ```sh
   docker compose exec elohim-hub elohim-hub login reset-password maple &&
     docker compose exec elohim-hub elohim-hub login reset-second-factor maple
   ```

   The temporary password stands on a line of its own, in the first half of what this shows. In this order, your old password doesn't work any more when the authenticator goes.

2. Sign in with the temporary password right away, with its dashes. It works for an hour. If you have to wait, [get past it](#get-past-a-wait).
3. Choose a new password, and press **Save new password**.
4. Scan the QR code with the app on the new phone, enter the code that the app shows, and press **Turn on and sign in**.
5. Save the new recovery codes, and press **Continue**.

## If the app's code is refused

- **Each code works once.** Wait until the app shows the next one.
- **The app may have more than one entry** for the hub. Only the one that you set up last works.
- **The clocks have to be right,** on the phone and on the hub's machine: the two may differ by half a minute at most. Let the phone set its time by itself, and compare it with that of the machine:

  ```sh
  date
  ```

  If the machine's time is wrong, set it right. Until then, a recovery code works wherever the page has **Use a recovery code**.

After five wrong codes you have to wait. Then [get past the wait](#get-past-a-wait) once you know what was wrong.
