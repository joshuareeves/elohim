import type { Screen } from "../api/screen.gen";
import declaration from "../../../internal/hub/screens/core/settings.json";

/** The Settings declaration that the hub embeds and validates, as `HostScreen` is the host's. */
export const SettingsScreen = declaration as unknown as Screen;
