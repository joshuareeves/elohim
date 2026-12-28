import type {
  BannerOptions,
  ChartOptions,
  CodeOptions,
  DeveloperModeOptions,
  DiskUsageOptions,
  FormOptions,
  GroupedTemperaturesOptions,
  HeaderActionOptions,
  HostBannersOptions,
  HostEnrollmentOptions,
  HostHeaderOptions,
  HostListOptions,
  HostModulesOptions,
  HostTokenOptions,
  HubBackupOptions,
  HubRestoreOptions,
  ModuleOriginOptions,
  OverviewOptions,
  Panel,
  PanelType,
  ReleaseStatusOptions,
  RestoreNoticeOptions,
  StatOptions,
  SummaryStripOptions,
  TableOptions,
  ZoneChipOptions,
  ZoneHeaderOptions,
  ZoneListOptions,
} from "../api/screen.gen";

/** Each panel type's options, as api/screen.schema.json defines them. */
export interface PanelOptionsByType {
  summaryStrip: SummaryStripOptions;
  table: TableOptions;
  stat: StatOptions;
  chart: ChartOptions;
  form: FormOptions;
  banner: BannerOptions;
  code: CodeOptions;
  headerAction: HeaderActionOptions;
  hostList: HostListOptions;
  hostHeader: HostHeaderOptions;
  hostBanners: HostBannersOptions;
  hostEnrollment: HostEnrollmentOptions;
  hostToken: HostTokenOptions;
  overview: OverviewOptions;
  releaseStatus: ReleaseStatusOptions;
  developerMode: DeveloperModeOptions;
  hubBackup: HubBackupOptions;
  hubRestore: HubRestoreOptions;
  restoreNotice: RestoreNoticeOptions;
  zoneList: ZoneListOptions;
  zoneHeader: ZoneHeaderOptions;
  zoneChip: ZoneChipOptions;
  groupedTemperatures: GroupedTemperaturesOptions;
  diskUsage: DiskUsageOptions;
  moduleOrigin: ModuleOriginOptions;
  hostModules: HostModulesOptions;
}

/**
 * A panel's options as its type's options. The generated `Panel` type can't
 * say which options go with which type (the schema applies them per type with
 * if/then rules); the hub checks every declaration against those rules before
 * serving it, which is what makes this cast sound. Narrow the panel's type
 * first (`panel.type === "chart"`). Types whose options are all optional
 * may omit them, and get an empty object.
 */
export function optionsOf<Type extends PanelType>(
  panel: Panel & { type: Type },
): PanelOptionsByType[Type] {
  return (panel.options ?? {}) as unknown as PanelOptionsByType[Type];
}

/** Whether a panel is of `type`, narrowing it so `optionsOf` gives that type's options. */
export function isPanelOf<Type extends PanelType>(
  panel: Panel,
  type: Type,
): panel is Panel & { type: Type } {
  return panel.type === type;
}
