import { useState, type ReactNode } from "react";
import { Pencil, Plus, Play, Pause, Server, Trash2 } from "lucide-react";
import { Select } from "../yads/components/Select";
import {
  type Api,
  type TunnelProfile,
  type TunnelProfiles,
  type ProfileUpdate,
} from "./api";
import {
  Button,
  Field,
  Form,
  Heading,
  Icon,
  StatusBadge,
  TextField,
  field,
} from "./ui";

export function ProfilePicker({
  profiles,
  selected,
  onSelect,
  disabled,
}: {
  profiles: TunnelProfile[];
  selected: string;
  onSelect: (id: string) => void;
  disabled: boolean;
}) {
  return (
    <Field label="Tunnel profile" className="profile-picker">
      <Select
        value={selected}
        disabled={disabled}
        onValueChange={(id) => {
          if (typeof id === "string") onSelect(id);
        }}
      >
        {profiles.map((p) => (
          <Select.Item key={p.id} value={p.id}>
            {p.label}
            {p.active ? "" : " (inactive)"}
          </Select.Item>
        ))}
      </Select>
    </Field>
  );
}

type Show = (title: string, content: (close: () => void) => ReactNode) => void;

export function Profiles({
  catalogue,
  api,
  refresh,
  show,
}: {
  catalogue: TunnelProfiles;
  api: Api;
  refresh: (select?: string) => Promise<void>;
  show: Show;
}) {
  function edit(profile?: TunnelProfile) {
    show(profile ? "Edit tunnel profile" : "Add tunnel profile", (close) => (
      <ProfileEditor
        profile={profile}
        api={api}
        close={close}
        refresh={refresh}
      />
    ));
  }

  function changeActive(profile: TunnelProfile) {
    const activate = !profile.active;
    show(
      activate ? "Activate tunnel profile?" : "Deactivate tunnel profile?",
      (close) => (
        <Form
          submit={activate ? "Activate profile" : "Deactivate profile"}
          cancel={close}
          action={async () => {
            await api.setProfileActive(profile.id, activate);
            close();
            await refresh(activate ? profile.id : undefined);
          }}
        >
          <p>
            <strong>{profile.label}</strong> · <code>{profile.tunnelId}</code>
          </p>
          <p className="subtle">
            {activate
              ? "This allows automatic sync to update Cloudflare ingress and DNS for this tunnel and its configured zones. Review the plan in Activity before activating."
              : "This stops automatic and manual changes for this profile. Existing tunnel ingress, DNS records, and Access applications stay as they are."}
          </p>
        </Form>
      ),
    );
  }

  return (
    <section className="panel" aria-labelledby="tunnel-profiles">
      <div className="bar panel-head">
        <Heading level={2} id="tunnel-profiles" className="line">
          <Icon icon={Server} /> Tunnels
        </Heading>
        {catalogue.enabled && (
          <Button
            appearance="secondary"
            startIcon={Plus}
            onClick={() => edit()}
          >
            Add tunnel profile
          </Button>
        )}
      </div>
      <div className="stack profile-list">
        <p className="subtle">
          Profiles use existing Cloudflare tunnels. Adding or activating a
          profile does not move routes between tunnels, start a connector, or
          restart Pangolin or Traefik.
        </p>
        {!catalogue.enabled && (
          <p className="subtle">
            Dashboard-managed profiles are disabled. Enable encrypted profile
            storage in the deployment settings to add a tunnel here.
          </p>
        )}
        {catalogue.profiles.length === 0 && (
          <p>
            {catalogue.enabled
              ? "No tunnel profiles yet. Add one to preview its routes before activating it."
              : "No tunnel profiles are configured."}
          </p>
        )}
        {catalogue.profiles.map((p) => (
          <article key={p.id} className="profile-row stack tight-stack">
            <div className="bar">
              <div className="line">
                <Heading level={3}>{p.label}</Heading>
                <StatusBadge tone={p.active ? "good" : "off"}>
                  {p.active ? "Active" : "Inactive"}
                </StatusBadge>
                {(p.legacy || p.id === "default") && (
                  <StatusBadge tone="off">Environment managed</StatusBadge>
                )}
              </div>
              {catalogue.enabled && !p.legacy && p.id !== "default" && (
                <div className="line tight">
                  <Button
                    appearance="secondary"
                    startIcon={Pencil}
                    onClick={() => edit(p)}
                  >
                    Edit
                  </Button>
                  <Button
                    appearance="secondary"
                    startIcon={p.active ? Pause : Play}
                    onClick={() => changeActive(p)}
                  >
                    {p.active ? "Deactivate" : "Activate"}
                  </Button>
                </div>
              )}
            </div>
            <dl className="profile-metadata small">
              <div>
                <dt>Account</dt>
                <dd>
                  <code>{p.accountId}</code>
                </dd>
              </div>
              <div>
                <dt>Tunnel</dt>
                <dd>
                  <code>{p.tunnelId}</code>
                </dd>
              </div>
              <div>
                <dt>Zones</dt>
                <dd>
                  {p.zones.map((z) => z.domain || z.id).join(", ") || "None"}
                </dd>
              </div>
              <div>
                <dt>Tunnel/DNS API token</dt>
                <dd>{p.hasToken ? "Configured" : "Not configured"}</dd>
              </div>
              <div>
                <dt>Access API token</dt>
                <dd>{p.hasAccessToken ? "Configured" : "Not configured"}</dd>
              </div>
              <div>
                <dt>Analytics token (read-only)</dt>
                <dd>{p.hasAnalyticsToken ? "Configured" : "Not configured"}</dd>
              </div>
              {p.accessTeam && (
                <div>
                  <dt>Access team</dt>
                  <dd>{p.accessTeam}</dd>
                </div>
              )}
            </dl>
          </article>
        ))}
      </div>
    </section>
  );
}

const maxZones = 16;

function ProfileEditor({
  profile,
  api,
  close,
  refresh,
}: {
  profile?: TunnelProfile;
  api: Api;
  close: () => void;
  refresh: (select?: string) => Promise<void>;
}) {
  const [zoneRows, setZoneRows] = useState([0]);
  const [nextZone, setNextZone] = useState(1);
  const credentialsEditable = !profile?.active;
  return (
    <Form
      submit={profile ? "Save changes" : "Create inactive profile"}
      cancel={close}
      action={async (data) => {
        const input: ProfileUpdate = { label: field(data, "label") };
        const token = field(data, "token");
        const accessToken = field(data, "accessToken");
        const accessTeam = field(data, "accessTeam");
        const analyticsToken = field(data, "analyticsToken");
        if (analyticsToken) input.analyticsToken = analyticsToken;
        if (token) input.token = token;
        if (accessToken || accessTeam) {
          if (!accessToken || !accessTeam)
            throw new Error(
              "Enter both the Access team and the Access API token.",
            );
          input.accessToken = accessToken;
          input.accessTeam = accessTeam;
        }
        if (profile) {
          await api.updateProfile(profile.id, input);
          close();
          await refresh();
        } else {
          const created = await api.createProfile({
            ...input,
            token,
            accountId: field(data, "accountId"),
            tunnelId: field(data, "tunnelId"),
            zones: zoneRows.map((i) => ({
              domain: field(data, "domain-" + i),
              id: field(data, "zone-" + i),
            })),
          });
          close();
          await refresh(created.id);
        }
      }}
    >
      <TextField
        name="label"
        label="Profile name"
        defaultValue={profile?.label}
        maxLength={96}
        required
      />
      {profile ? (
        <p className="subtle small">
          Account, tunnel, and zones cannot be changed.{" "}
          {profile.active
            ? "Deactivate the profile before replacing Tunnel/DNS or Access credentials."
            : "Leave replacement fields blank to keep the current credentials."}
        </p>
      ) : (
        <>
          <TextField
            name="accountId"
            label="Cloudflare account ID"
            maxLength={32}
            required
          />
          <TextField
            name="tunnelId"
            label="Cloudflare tunnel ID"
            hint="Use the ID of an existing tunnel, not its connector token."
            maxLength={36}
            required
          />
          <fieldset className="stack profile-zones">
            <legend>Zone scope</legend>
            {zoneRows.map((key, index) => (
              <div className="profile-zone" key={key}>
                <TextField
                  label={"Zone domain " + (index + 1)}
                  name={"domain-" + key}
                  maxLength={253}
                  required
                />
                <TextField
                  label={"Zone ID " + (index + 1)}
                  name={"zone-" + key}
                  maxLength={32}
                  required
                />
                {zoneRows.length > 1 && (
                  <Button
                    aria-label={"Remove zone " + (index + 1)}
                    appearance="ghost"
                    startIcon={Trash2}
                    onClick={() =>
                      setZoneRows((rows) => rows.filter((row) => row !== key))
                    }
                  />
                )}
              </div>
            ))}
            <div>
              <Button
                appearance="secondary"
                startIcon={Plus}
                disabled={zoneRows.length >= maxZones}
                onClick={() => {
                  setZoneRows((rows) => [...rows, nextZone]);
                  setNextZone(nextZone + 1);
                }}
              >
                Add zone
              </Button>
            </div>
          </fieldset>
        </>
      )}
      <TextField
        label="Analytics token (read-only)"
        name="analyticsToken"
        type="password"
        autoComplete="new-password"
        hint={
          profile?.hasAnalyticsToken
            ? "Configured. Leave blank to keep it."
            : "Optional. Use a separate Cloudflare Zone Analytics Read token."
        }
        maxLength={4096}
      />
      {credentialsEditable && (
        <>
          <TextField
            label={
              profile
                ? "Replacement tunnel/DNS API token"
                : "Tunnel/DNS API token"
            }
            name="token"
            type="password"
            autoComplete="new-password"
            maxLength={4096}
            required={!profile}
          />
          <fieldset className="stack profile-zones">
            <legend>Cloudflare Access (optional)</legend>
            <TextField
              name="accessTeam"
              label="Access team"
              hint={
                profile?.accessTeam
                  ? "Current team: " + profile.accessTeam
                  : "Enter the Cloudflare Zero Trust team name."
              }
              maxLength={253}
            />
            <TextField
              name="accessToken"
              label={
                profile ? "Replacement Access API token" : "Access API token"
              }
              type="password"
              autoComplete="new-password"
              maxLength={4096}
            />
          </fieldset>
        </>
      )}
    </Form>
  );
}
