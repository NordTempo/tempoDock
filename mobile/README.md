# Dock for phones

The Dock app for iPhone and Android: what needs you on every Dock server
you sign in to, your services, and what people and agents did. Built with
Expo.

```sh
pnpm install
pnpm web      # run it in a browser
pnpm start    # or on a phone with a `development` build (below): scan the QR code
pnpm check    # types, Biome, unit tests, Expo's dependency check
```

Sign in with your server's address, as you open it in a browser. The app
opens the server's sign-in page, where you approve the code the app
shows, like `dock login` does.

## Builds

EAS builds the app in Expo's cloud (`eas.json`, the `tempo-dock` project
of the `nordtempo` organization). Sign in once with
`pnpm dlx eas-cli@28 login`, then from `mobile/`:

```sh
pnpm testflight                                                          # an iPhone build, sent to TestFlight
pnpm dlx eas-cli@28 build --profile preview --platform android           # an APK to install by link
pnpm dlx eas-cli@28 build --profile simulator --platform ios             # does the native side build? needs no Apple account
```

| Profile | What | Installs |
|---|---|---|
| `development` | A dev client: the app's native side, loading JavaScript from `pnpm start`. Expo Go can't run the app: it lacks the widgets | By link, on registered phones |
| `simulator` | The release app for the iOS Simulator or an Android emulator | By hand |
| `preview` | The release app | By link: registered iPhones, an APK on Android |
| `production` | The store build; EAS raises the build number | TestFlight; on Play's internal track as a draft, rolled out in the Play Console |

`pnpm testflight` needs a paid Apple Developer membership. The first run
asks for the Apple sign-in, then makes the certificates, the app
(`com.nordtempo.dock`), its App Group (`group.com.nordtempo.dock`), the
push key and an App Store Connect key for the upload: say yes to each.
App Store Connect admins get the build in the TestFlight app without a
review; add other team members to its internal group there. People
outside the team need Apple's beta review first.

`version` in `app.json` is what people see; EAS keeps the build numbers.
Pushes on Android also need a Firebase project: its
`google-services.json`, named in `app.json` as
`android.googleServicesFile`, and its FCM V1 key in EAS.
