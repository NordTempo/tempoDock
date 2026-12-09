# Dock for phones

The Dock app for iPhone and Android: what needs you on every Dock server
you sign in to, your services, and what people and agents did. Built with
Expo.

```sh
pnpm install
pnpm start    # scan the QR code with Expo Go on your phone
pnpm web      # or run it in a browser
pnpm check    # types, Biome, unit tests, Expo's dependency check
```

Sign in with your server's address, as you open it in a browser. The app
opens the server's sign-in page, where you approve the code the app
shows, like `dock login` does.

## Builds and the stores

EAS builds the app in Expo's cloud (`eas.json`) and sends it to the
stores. Run its CLI with `pnpm dlx eas-cli@28 <command>` (below, `eas`)
from `mobile/`.

| Profile | What | Installs |
|---|---|---|
| `development` | A dev client: the app's native side, loading JavaScript from `pnpm expo start --dev-client` | By link, on registered phones |
| `preview` | The release app | By link: ad hoc on registered iPhones, an APK on Android |
| `production` | The store build; EAS raises the build number | TestFlight and Play's internal track |

`version` in `app.json` is what people see: raise it for each store
release. EAS keeps the build numbers (`appVersionSource: remote`).

### Once

1. **Expo.** Make an organization (`nordtempo`) at expo.dev, then
   `eas login` and `eas init`: it writes the project's id and owner into
   `app.json`. Commit that.
2. **Apple.** Join the Apple Developer Program as NordTempo, the
   organization (a D-U-N-S number). The first `eas build -p ios` signs
   in to Apple and makes the certificates and profiles, and the first
   `eas submit -p ios` makes the app in App Store Connect
   (`com.nordtempo.dock`).
3. **Google.** Open a Play Console organization account as NordTempo
   (the same D-U-N-S number) and create the app, Tempo Dock. Make a
   Google Cloud service account with release rights in Play Console ›
   Users and permissions, then upload its JSON key to EAS:
   `eas credentials -p android` › Google Service Account. The key stays
   out of the repository.
4. **Push.** The app gets a push token only with the project id from
   `eas init` and both stores' push credentials. iOS: `eas credentials
   -p ios` › Push Notifications › let EAS make an APNs key. Android:
   make a Firebase project with an Android app `com.nordtempo.dock`, put
   its `google-services.json` where `app.json`'s
   `android.googleServicesFile` points, and upload an FCM V1 service
   account key: `eas credentials -p android` › Google Service Account ›
   FCM V1.
5. **Review server.** The stores' reviewers sign in to a Dock server.
   On a Dock server the internet reaches, ideally one that runs none of
   your production apps, add a service from the image
   `ghcr.io/nordtempo/dock-demo:<a release with -reviewer>`, port 7070,
   health check `/api/v1/health`, at `review.nordtempo.com`, with this
   start command (arguments to the image's entrypoint, in exec form)

   ```json
   ["-config", "/demo/review.toml", "-reviewer", "reviewer@acme.example", "-reset", "0"]
   ```

   and a secret variable `DOCK_REVIEWER_PASSWORD` (a long random
   password). Sign in to it once with the app. Redeploy it only between
   reviews: a restart starts it again from the seed.
6. **Listings.** Fill both consoles from `store/` (its README says which
   file goes where, the privacy answers and the screenshots).

### Your phone first

```sh
eas device:create                          # register your iPhone for ad hoc installs
eas build --profile preview --platform all
```

Open the links EAS prints on the phone. Sign in, then try sign-out,
Face ID and push there: they only work on a real phone.

### Each release

```sh
eas build --profile production --platform all
eas submit --profile production --platform ios --latest      # to TestFlight
eas submit --profile production --platform android --latest  # to Play's internal track, as a draft
```

- Google takes a new app's first upload only by hand: download the
  `.aab` from the build's page and upload it in Play Console › Testing ›
  Internal testing. `eas submit` works from the second build on.
- Install from TestFlight and Play's internal test, then send each for
  review: App Store Connect › the version › Add for Review; Play Console
  › promote the internal release to Production.
