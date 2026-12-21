import { useQuery } from "@tanstack/react-query";
import { useId, useState } from "react";
import { useShortcuts } from "../../shell/keys";
import { Dialog } from "../../ui/Dialog";
import { isoDay, plural } from "../../ui/format";
import {
  Button,
  Confirm,
  ErrorText,
  MoreItem,
  MoreMenu,
  Page,
  Panel,
} from "../../ui/kit";
import {
  Field,
  Fields,
  Footer,
  input,
  invalid,
  useValidation,
} from "../create/form";
import { OrgSettingsBar } from "../org/SettingsBar";
import {
  type Certificate,
  certificateQueries,
  daysLeft,
  useAddCertificate,
  useRemoveCertificate,
} from "./data";

/**
 * Settings › Certificates (ADR 0112, mock B): the organization's own TLS
 * certificates for names Let's Encrypt can't cover. One table of them
 * with their expiry and the domains each serves, a line over it while one
 * that serves domains is close to its end, and Upload in the bar, which
 * opens the form. Keys are write-only. Managing them takes
 * domains edit on the whole org; the API says so to anyone else.
 */
export function CertificatesPage() {
  const certs = useQuery(certificateQueries.list());
  const [adding, setAdding] = useState(false);
  useShortcuts([
    { key: "n", label: "upload certificate", run: () => setAdding(true) },
  ]);
  const list = certs.data ?? [];
  const ending = list.filter(
    (c) =>
      c.domains.length > 0 &&
      (c.status === "expiring" || c.status === "expired"),
  );
  return (
    <>
      <OrgSettingsBar
        actions={
          !certs.error && (
            <Button primary onClick={() => setAdding(true)}>
              Upload certificate <kbd>N</kbd>
            </Button>
          )
        }
      />
      <Page>
        {certs.error ? (
          <ErrorText error={certs.error} />
        ) : (
          <>
            {ending.map((c) => (
              <EndingLine key={c.id} cert={c} />
            ))}
            {list.length === 0
              ? certs.isSuccess && (
                  <p className="text-mut">
                    No certificates of your own. Domains get theirs from Let's
                    Encrypt; upload one for a Cloudflare origin or a CA of your
                    own.
                  </p>
                )
              : list.length > 0 && <CertificateTable certs={list} />}
            {adding && <UploadDialog onClose={() => setAdding(false)} />}
          </>
        )}
      </Page>
    </>
  );
}

function EndingLine({ cert: c }: { cert: Certificate }) {
  const left = daysLeft(c.not_after);
  const n = c.domains.length;
  const what = `${c.names[0]} ${left < 0 ? `expired on ${isoDay(c.not_after)}` : `expires in ${plural(left, "day")}`}`;
  return (
    <p
      role="status"
      className={`rounded-ctl border px-3 py-2 ${left < 0 ? "border-fail-edge bg-fail-bg text-fail" : "border-warn-edge bg-stage-bg text-warn-text"}`}
    >
      {what} and serves {plural(n, "domain")}.{" "}
      {left < 0
        ? "They get Let's Encrypt certificates where it can issue them; upload a renewed certificate."
        : "Upload its renewal: the one that expires last takes over at once."}
    </p>
  );
}

function CertificateTable({ certs }: { certs: Certificate[] }) {
  return (
    <Panel>
      <table>
        <thead>
          <tr>
            <th>Names</th>
            <th className="max-sm:hidden">Issuer</th>
            <th className="max-sm:hidden">Expires</th>
            <th className="max-sm:hidden">Serves</th>
            <th className="max-sm:hidden">Uploaded</th>
            <th>
              <span className="sr-only">Actions</span>
            </th>
          </tr>
        </thead>
        <tbody>
          {certs.map((c) => (
            <CertificateRow key={c.id} cert={c} />
          ))}
        </tbody>
      </table>
    </Panel>
  );
}

function Expiry({ cert: c }: { cert: Certificate }) {
  const left = daysLeft(c.not_after);
  const when =
    left < 0
      ? "expired"
      : left >= 730
        ? `${Math.floor(left / 365)} years`
        : plural(left, "day");
  const tone =
    c.status === "expired"
      ? "text-fail"
      : c.status === "expiring"
        ? "text-warn"
        : "";
  return (
    <span className={tone}>
      {isoDay(c.not_after)} <span className={tone || "text-mut"}>· {when}</span>
    </span>
  );
}

function CertificateRow({ cert: c }: { cert: Certificate }) {
  const remove = useRemoveCertificate();
  const [asking, setAsking] = useState(false);
  const cli = `dock certificate remove ${c.id}`;
  const unused = c.domains.length === 0;
  return (
    <tr className="hover:bg-hover">
      <td className="py-2 font-mono max-sm:w-full max-sm:wrap-anywhere max-sm:whitespace-normal">
        {c.names.slice(0, shownDomains).map((n, i) => (
          <div key={n} className={i > 0 ? "text-mut" : ""}>
            {n}
          </div>
        ))}
        {c.names.length > shownDomains && (
          <div className="font-sans text-mut">
            and {c.names.length - shownDomains} more
          </div>
        )}
        <div className="font-sans text-xs sm:hidden">
          <Expiry cert={c} />
          <div className="text-mut">
            {c.issuer}
            {!c.public && " · not public"} · {c.created_by}{" "}
            {isoDay(c.created_at)}
          </div>
          <div className="text-mut">
            {unused
              ? "serves nothing"
              : `serves ${c.domains
                  .slice(0, shownDomains)
                  .map((d) => d.hostname)
                  .join(
                    ", ",
                  )}${c.domains.length > shownDomains ? ` and ${c.domains.length - shownDomains} more` : ""}`}
          </div>
        </div>
      </td>
      <td className="py-2 max-sm:hidden">
        {c.issuer}
        {!c.public && <span className="text-mut"> · not public</span>}
      </td>
      <td className="py-2 max-sm:hidden">
        <Expiry cert={c} />
      </td>
      <td className="py-2 font-mono whitespace-normal max-sm:hidden">
        {unused ? (
          <span className="font-sans text-mut">
            {c.status === "expired"
              ? "nothing"
              : "nothing: no domain matches, or a later one covers them"}
          </span>
        ) : (
          <>
            {c.domains.slice(0, shownDomains).map((d) => (
              <div
                key={d.hostname}
                title={`${d.project}/${d.environment}/${d.service}`}
              >
                {d.hostname}
              </div>
            ))}
            {c.domains.length > shownDomains && (
              <div className="font-sans text-mut">
                and {c.domains.length - shownDomains} more (
                <span className="font-mono">dock certificate list --json</span>)
              </div>
            )}
          </>
        )}
      </td>
      <td className="py-2 text-mut max-sm:hidden">
        {c.created_by} · {isoDay(c.created_at)}
      </td>
      <td className="py-1.5 text-right sm:w-full">
        <MoreMenu label={`More for certificate ${c.id}`}>
          {(close) => (
            <MoreItem
              close={close}
              danger
              cli={cli}
              disabled={remove.isPending}
              onClick={() => setAsking(true)}
            >
              Remove certificate…
            </MoreItem>
          )}
        </MoreMenu>
        {asking && (
          <Confirm
            danger
            action={`Remove the certificate for ${c.names[0]}`}
            cli={cli}
            pending={remove.isPending}
            error={remove.error}
            onConfirm={() =>
              remove.mutate(c.id, { onSuccess: () => setAsking(false) })
            }
            onCancel={() => {
              remove.reset();
              setAsking(false);
            }}
          >
            {unused
              ? "It serves no domain now."
              : `${hostList(c.domains.map((d) => d.hostname))} get another uploaded certificate that covers them, or Let's Encrypt certificates, at once.`}
          </Confirm>
        )}
      </td>
    </tr>
  );
}

const shownDomains = 5;

function hostList(hosts: string[]) {
  if (hosts.length <= shownDomains) return hosts.join(", ");
  return `${hosts.slice(0, shownDomains).join(", ")} and ${hosts.length - shownDomains} more`;
}

function readFile(
  file: File | undefined,
  limit: number,
  set: (text: string) => void,
  refuse: (why: string) => void,
) {
  if (!file) return;
  if (file.size > limit) {
    refuse(
      `${file.name} is larger than ${limit >> 10} KB; choose the PEM file itself`,
    );
    return;
  }
  refuse("");
  void file.text().then(set);
}

const maxChain = 64 << 10;
const maxKey = 16 << 10;

function UploadDialog({ onClose }: { onClose: () => void }) {
  const add = useAddCertificate();
  const [chain, setChain] = useState("");
  const [key, setKey] = useState("");
  const [domain, setDomain] = useState("");
  const [fileError, setFileError] = useState("");
  const host = domain.trim();
  const cli = `dock certificate add --cert chain.pem --key key.pem${host ? ` --domain ${host}` : ""}`;
  const v = useValidation();
  const noChain = !chain.trim();
  const noKey = !key.trim();
  return (
    <Dialog title="Upload certificate" onClose={onClose} wide>
      <form
        ref={v.form}
        className="flex flex-col gap-4"
        onSubmit={(e) => {
          e.preventDefault();
          if (!v.check(!noChain && !noKey)) return;
          add.mutate(
            { chain, key, domain: host || undefined },
            { onSuccess: onClose },
          );
        }}
      >
        <PemField
          label="Certificate chain (PEM)"
          error={v.required(noChain, "Paste the chain or choose its file.")}
          kind="CERTIFICATE"
          accept=".pem,.crt,.cer,text/plain"
          limit={maxChain}
          value={chain}
          onChange={setChain}
          onRefuse={setFileError}
        />
        <PemField
          label="Private key (PEM)"
          note="Stored encrypted and never shown again."
          error={v.required(noKey, "Paste the key or choose its file.")}
          kind="PRIVATE KEY"
          accept=".pem,.key,text/plain"
          limit={maxKey}
          value={key}
          onChange={setKey}
          onRefuse={setFileError}
        />
        {fileError && (
          <span role="alert" className="text-fail">
            {fileError}
          </span>
        )}
        <Fields>
          <Field
            label="Check a domain"
            note="Refuses the certificate if it doesn't cover this name."
          >
            <input
              placeholder="optional"
              value={domain}
              onChange={(e) => setDomain(e.target.value)}
              spellCheck={false}
              className={input}
            />
          </Field>
        </Fields>
        <Footer
          submit={add.isPending ? "Uploading…" : "Upload certificate"}
          pending={add.isPending}
          problem={v.problem([noChain && "the chain", noKey && "its key"])}
          error={add.error}
          cli={[cli]}
          onClose={onClose}
        />
      </form>
    </Dialog>
  );
}

function PemField({
  label,
  note,
  error,
  kind,
  accept,
  limit,
  value,
  onChange,
  onRefuse,
}: {
  label: string;
  note?: string;
  error?: string;
  kind: "CERTIFICATE" | "PRIVATE KEY";
  accept: string;
  limit: number;
  value: string;
  onChange: (text: string) => void;
  onRefuse: (why: string) => void;
}) {
  const id = useId();
  return (
    <div className="flex flex-col gap-1.5">
      <span className="flex items-center justify-between gap-2">
        <label htmlFor={id} className="text-xs text-faint">
          {label}
        </label>
        <label className="btn sm cursor-pointer has-focus-visible:outline-2 has-focus-visible:outline-info">
          <input
            type="file"
            accept={accept}
            className="sr-only"
            onChange={(e) =>
              readFile(e.target.files?.[0], limit, onChange, onRefuse)
            }
          />
          Choose file
        </label>
      </span>
      <textarea
        id={id}
        rows={5}
        value={value}
        onChange={(e) => onChange(e.target.value)}
        placeholder={`-----BEGIN ${kind}-----`}
        spellCheck={false}
        autoComplete="off"
        aria-invalid={!!error}
        data-autofocus={kind === "CERTIFICATE" || undefined}
        className={`field font-mono text-xs ${invalid(error)}`}
      />
      {error ? (
        <span role="alert" className="-mt-0.5 text-xs text-fail">
          {error}
        </span>
      ) : (
        note && <span className="-mt-0.5 text-xs text-mut">{note}</span>
      )}
    </div>
  );
}
