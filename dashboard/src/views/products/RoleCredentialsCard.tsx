// Login credentials of the product's automation repo (ROLE_LOGIN_CREDENTIALS.md section 6): one SUT
// account per role, stored encrypted in the app and sent to every case run as QA_ROLE_<ROLE>_USERNAME /
// _PASSWORD. Passwords are write-only: the browser only learns that one is set.
import { FormEvent, useCallback, useEffect, useState } from 'react';
import { AlertTriangle, KeyRound, Pencil, Plus, Trash2 } from 'lucide-react';
import Modal from '../../components/Modal';
import SecretField from '../../components/SecretField';
import SubmitButton from '../../components/SubmitButton';
import { useToast } from '../../components/Toast';
import { errorText, isAbort } from '../knowledge/api';
import { inputCls } from '../knowledge/styles';
import { ApiError, Product } from './api';
import {
  MAX_ROLES,
  RoleCredential,
  RoleCredentialsResponse,
  ago,
  createRoleCredential,
  deleteAllRoleCredentials,
  deleteRoleCredential,
  getRoleCredentials,
  rolePasswordProblem,
  roleNameProblem,
  roleUsernameProblem,
  updateRoleCredential,
} from '../settings/api';

const isStale = (e: unknown) => e instanceof ApiError && e.status === 409 && e.body?.code === 'stale';

const DELIVERY_TEXT: Record<string, string> = {
  no_runner_env: 'Not sent to runs: the runner environment of this product is not stored in the app. Import the host env file in the runner environment card first.',
  runner_env_unreadable: 'Not sent to runs: the runner environment stored in the app cannot be read.',
  over_limit: 'Not sent to runs: the runner environment plus these accounts exceed the size limits.',
};

type Editing = { mode: 'add' } | { mode: 'edit'; cred: RoleCredential };
type Deleting = { role: string } | { all: true };

export default function RoleCredentialsCard({ product }: { product: Product }) {
  const toast = useToast();
  const [data, setData] = useState<RoleCredentialsResponse | null>(null);
  const [loadErr, setLoadErr] = useState<string | null>(null);
  const [hidden, setHidden] = useState(false);
  const [editing, setEditing] = useState<Editing | null>(null);
  const [deleting, setDeleting] = useState<Deleting | null>(null);

  const load = useCallback(
    (signal?: AbortSignal) =>
      getRoleCredentials(product.id, signal)
        .then((r) => {
          setData(r);
          setLoadErr(null);
        })
        .catch((e) => {
          if (isAbort(e)) return;
          if (e instanceof ApiError && e.status === 403) setHidden(true);
          else setLoadErr(errorText(e, 'Could not load the login credentials'));
        }),
    [product.id],
  );

  useEffect(() => {
    const ac = new AbortController();
    void load(ac.signal);
    return () => ac.abort();
  }, [load]);

  /** A write failed. A stale version reloads and closes the dialog; otherwise the message is returned. */
  const writeFailed = (err: unknown, fallback: string): string | null => {
    if (isStale(err)) {
      toast.error('The login credentials were changed by someone else and have been reloaded. Check them and try again.');
      setEditing(null);
      setDeleting(null);
      void load();
      return null;
    }
    return errorText(err, fallback);
  };

  if (hidden) return null;

  const roles = data?.roles ?? [];
  const clashes = data?.clashes ?? [];
  const canEdit = !!data?.can_edit;
  const repo = data?.automation_repo ?? null;
  const canAdd = canEdit && !!repo && roles.length < MAX_ROLES && !data?.error;

  const readOnlyWhy =
    data?.read_only_reason === 'impersonating'
      ? 'You are viewing as another user: stop impersonating to edit.'
      : data?.read_only_reason === 'storage_disabled'
        ? 'Configuration storage is off on this server (QATOOL_CONFIG_KEY is not set).'
        : data?.read_only_reason === 'role'
          ? 'Read-only: only an Admin can change the login credentials.'
          : null;

  const deliveryText = data && data.delivery !== 'ok' && data.delivery !== 'none' ? DELIVERY_TEXT[data.delivery] ?? 'Not sent to runs.' : null;

  return (
    <section className="card" aria-labelledby={`role-creds-${product.id}`}>
      <div className="card-header flex flex-wrap items-center justify-between gap-2">
        <div>
          <h3 id={`role-creds-${product.id}`} className="text-lg font-semibold">
            Login credentials
          </h3>
          <p className="text-sm text-gray-500">
            {repo ? (
              <>
                Automation repo: <span className="font-medium text-gray-700">{repo.name}</span>. One account per role, sent to every case run. Applies to the next run.
              </>
            ) : (
              'The accounts the automation repo signs in with, one per role.'
            )}
          </p>
        </div>
        {data?.stored && data.updated_by && (
          <span className="text-xs text-gray-500" title={data.updated_at}>
            Saved by {data.updated_by} · {ago(data.updated_at)}
          </span>
        )}
      </div>
      <div className="card-body space-y-4">
        {loadErr && (
          <p role="alert" className="text-sm text-red-700">
            {loadErr}
          </p>
        )}
        {!data && !loadErr && (
          <div className="space-y-2 animate-pulse" aria-busy="true" aria-label="Loading the login credentials">
            <div className="h-9 bg-gray-100 rounded-lg" />
            <div className="h-9 bg-gray-100 rounded-lg" />
          </div>
        )}
        {data && (
          <>
            {data.error && (
              <p role="status" className="text-sm text-red-700 bg-red-50 border border-red-100 rounded-lg px-3 py-2">
                {data.error}
              </p>
            )}
            {!repo && <p className="text-sm text-gray-600">This product has no automation repo, so there is nothing to sign in with.{roles.length > 0 && canEdit ? ' The accounts below can only be deleted.' : ''}</p>}
            {deliveryText && (
              <p role="status" className="flex items-start gap-2 text-sm text-amber-800 bg-amber-50 border border-amber-200 rounded-lg px-3 py-2">
                <AlertTriangle className="w-4 h-4 mt-0.5 shrink-0" aria-hidden="true" />
                <span>
                  {deliveryText}
                  {data.delivery_message ? <span className="block text-xs mt-0.5 break-words">{data.delivery_message}</span> : null}
                </span>
              </p>
            )}
            {clashes.length > 0 && (
              <p role="status" className="flex items-start gap-2 text-sm text-amber-800 bg-amber-50 border border-amber-200 rounded-lg px-3 py-2">
                <AlertTriangle className="w-4 h-4 mt-0.5 shrink-0" aria-hidden="true" />
                <span>
                  The runner environment also sets {clashes.map((n, i) => (
                    <span key={n}>
                      {i > 0 && ', '}
                      <code className="text-xs">{n}</code>
                    </span>
                  ))}
                  . The value from this card wins on a run; remove {clashes.length === 1 ? 'it' : 'them'} from the runner environment (it cannot be saved again until then).
                </span>
              </p>
            )}
            {readOnlyWhy && <p className="text-sm text-gray-600">{readOnlyWhy}</p>}
            {repo && roles.length === 0 && !data.error && <p className="text-sm text-gray-600">No role accounts yet.{canAdd ? ' Add one per role the specs sign in as.' : ''}</p>}

            {roles.length > 0 && (
              <div className="overflow-x-auto">
                <table className="w-full text-sm">
                  <thead>
                    <tr className="text-left text-xs font-medium uppercase tracking-wide text-gray-500 border-b border-gray-200">
                      <th scope="col" className="py-2 pr-3">Role</th>
                      <th scope="col" className="py-2 pr-3">Username</th>
                      <th scope="col" className="py-2 pr-3">Password</th>
                      <th scope="col" className="py-2 pr-3">Variables</th>
                      {canEdit && (
                        <th scope="col" className="py-2">
                          <span className="sr-only">Actions</span>
                        </th>
                      )}
                    </tr>
                  </thead>
                  <tbody>
                    {roles.map((c) => (
                      <tr key={c.role} className="border-b border-gray-100 last:border-0 align-top">
                        <td className="py-2 pr-3 font-medium text-gray-900 font-mono">{c.role}</td>
                        <td className="py-2 pr-3 font-mono break-all">{c.username}</td>
                        <td className="py-2 pr-3">
                          {c.password_set ? (
                            <span className="inline-flex items-center gap-1.5 text-gray-600">
                              <KeyRound className="w-4 h-4 text-gray-400" aria-hidden="true" />
                              <span aria-hidden="true" className="tracking-widest">
                                ••••••••
                              </span>
                              <span className="sr-only">set</span>
                            </span>
                          ) : (
                            <span className="text-gray-500">not set</span>
                          )}
                        </td>
                        <td className="py-2 pr-3 font-mono text-xs text-gray-600">
                          <span className="block">{c.env_username}</span>
                          <span className="block">{c.env_password}</span>
                        </td>
                        {canEdit && (
                          <td className="py-2 whitespace-nowrap text-right">
                            {repo && (
                              <button
                                type="button"
                                className="h-8 w-8 inline-flex items-center justify-center rounded-md text-gray-500 hover:text-gray-900 hover:bg-gray-100"
                                onClick={() => setEditing({ mode: 'edit', cred: c })}
                                aria-label={`Edit ${c.role}`}
                                disabled={!!data.error}
                              >
                                <Pencil className="w-4 h-4" aria-hidden="true" />
                              </button>
                            )}
                            <button
                              type="button"
                              className="h-8 w-8 inline-flex items-center justify-center rounded-md text-gray-500 hover:text-red-700 hover:bg-red-50"
                              onClick={() => setDeleting({ role: c.role })}
                              aria-label={`Delete ${c.role}`}
                            >
                              <Trash2 className="w-4 h-4" aria-hidden="true" />
                            </button>
                          </td>
                        )}
                      </tr>
                    ))}
                  </tbody>
                </table>
              </div>
            )}

            {canEdit && (canAdd || data.stored) && (
              <div className="flex flex-wrap items-center gap-2">
                {canAdd && (
                  <button type="button" className="btn btn-secondary h-9 px-3 text-sm inline-flex items-center gap-1.5" onClick={() => setEditing({ mode: 'add' })}>
                    <Plus className="w-4 h-4" aria-hidden="true" /> Add role
                  </button>
                )}
                {repo && roles.length >= MAX_ROLES && <span className="text-xs text-gray-500">At most {MAX_ROLES} roles.</span>}
                <span className="flex-1" />
                {data.stored && (
                  <button type="button" className="btn btn-secondary h-9 px-3 text-sm text-red-700" onClick={() => setDeleting({ all: true })}>
                    Delete all
                  </button>
                )}
              </div>
            )}
          </>
        )}
      </div>

      {editing && data && (
        <RoleDialog
          editing={editing}
          taken={roles.map((r) => r.role)}
          onClose={() => setEditing(null)}
          onSave={async (v) => {
            try {
              const r =
                editing.mode === 'add'
                  ? await createRoleCredential(product.id, { role: v.role, username: v.username, password: v.password }, data.version)
                  : await updateRoleCredential(product.id, editing.cred.role, { username: v.username, password: v.password || undefined }, data.version);
              setData(r);
              setEditing(null);
              toast.success(`${editing.mode === 'add' ? 'Added' : 'Saved'} ${v.role}. It applies to the next run.`);
              return null;
            } catch (err) {
              return writeFailed(err, 'Could not save');
            }
          }}
        />
      )}

      {deleting && data && (
        <DeleteDialog
          what={'all' in deleting ? 'all login credentials of this product' : `the login of ${deleting.role}`}
          onClose={() => setDeleting(null)}
          onConfirm={async () => {
            try {
              const r = 'all' in deleting ? await deleteAllRoleCredentials(product.id, data.version) : await deleteRoleCredential(product.id, deleting.role, data.version);
              setData(r);
              setDeleting(null);
              toast.success('all' in deleting ? 'All login credentials deleted.' : `Deleted ${deleting.role}.`);
              return null;
            } catch (err) {
              return writeFailed(err, 'Could not delete');
            }
          }}
        />
      )}
    </section>
  );
}

interface RoleValues {
  role: string;
  username: string;
  password: string;
}

/** Add / edit one role. Mounted only while open. `onSave` resolves to an error message, or null when done. */
function RoleDialog({ editing, taken, onClose, onSave }: { editing: Editing; taken: string[]; onClose: () => void; onSave: (v: RoleValues) => Promise<string | null> }) {
  const isEdit = editing.mode === 'edit';
  const [role, setRole] = useState(isEdit ? editing.cred.role : '');
  const [username, setUsername] = useState(isEdit ? editing.cred.username : '');
  const [password, setPassword] = useState('');
  const [touched, setTouched] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);

  const roleErr = isEdit ? null : roleNameProblem(role) ?? (taken.includes(role) ? 'This role is already listed.' : null);
  const userErr = roleUsernameProblem(username);
  const passErr = rolePasswordProblem(password, !isEdit);
  const unchanged = isEdit && username === editing.cred.username && password === '';
  const valid = !roleErr && !userErr && !passErr && !unchanged;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setTouched(true);
    if (!valid || busy) return;
    setBusy(true);
    setErr(null);
    const msg = await onSave({ role, username, password });
    // On success or a stale reload the parent unmounts this dialog.
    if (msg) {
      setErr(msg);
      setBusy(false);
    }
  };

  // A problem shows once the field has input or after a submit attempt.
  const show = (field: string, problem: string | null): string | null => (touched || field !== '' ? problem : null);
  const roleShown = show(role, roleErr);
  const userShown = show(username, userErr);
  const passShown = show(password, passErr);

  return (
    <Modal title={isEdit ? `Edit login: ${editing.cred.role}` : 'Add a role login'} onClose={() => !busy && onClose()}>
      <form onSubmit={submit} className="space-y-3" noValidate>
        <label className="block">
          <span className="block text-sm font-medium text-gray-700 mb-1">Role</span>
          <input
            className={`${inputCls} w-full font-mono ${roleShown ? 'border-red-400' : ''}`}
            value={role}
            onChange={(e) => setRole(e.target.value.trim().toLowerCase())}
            readOnly={isEdit}
            disabled={busy}
            maxLength={30}
            placeholder="ward-nurse"
            aria-invalid={!!roleShown || undefined}
            aria-describedby="role-cred-role-help"
            spellCheck={false}
            autoComplete="off"
            autoFocus={!isEdit}
          />
          <span id="role-cred-role-help" className={`block text-xs mt-1 ${roleShown ? 'text-red-700' : 'text-gray-500'}`}>
            {roleShown || (isEdit ? 'The role cannot be renamed: delete it and add a new one.' : 'Lower-case letters and digits joined by hyphens, at most 30 characters.')}
          </span>
        </label>
        <label className="block">
          <span className="block text-sm font-medium text-gray-700 mb-1">Username</span>
          <input
            className={`${inputCls} w-full font-mono ${userShown ? 'border-red-400' : ''}`}
            value={username}
            onChange={(e) => setUsername(e.target.value)}
            disabled={busy}
            aria-invalid={!!userShown || undefined}
            aria-describedby={userShown ? 'role-cred-user-err' : undefined}
            spellCheck={false}
            autoComplete="off"
            autoFocus={isEdit}
          />
          {userShown && (
            <span id="role-cred-user-err" className="block text-xs mt-1 text-red-700">
              {userShown}
            </span>
          )}
        </label>
        <div>
          <span className="block text-sm font-medium text-gray-700 mb-1">Password</span>
          <SecretField label="Password" value={password} onChange={setPassword} invalid={!!passShown} disabled={busy} placeholder={isEdit ? 'leave empty to keep the stored password' : 'at least 8 characters'} />
          <span className={`block text-xs mt-1 ${passShown ? 'text-red-700' : 'text-gray-500'}`}>
            {passShown || 'Encrypted on the server and never shown again.'}
          </span>
        </div>
        {err && (
          <p role="alert" className="text-sm text-red-700 break-words">
            {err}
          </p>
        )}
        <div className="flex justify-end gap-2 pt-2">
          <button type="button" className="btn btn-secondary h-9 px-3 text-sm" onClick={onClose} disabled={busy}>
            Cancel
          </button>
          <SubmitButton type="submit" loading={busy} loadingLabel="Saving…" disabled={busy || unchanged} className="btn btn-primary h-9 px-3 text-sm">
            {isEdit ? 'Save' : 'Add'}
          </SubmitButton>
        </div>
      </form>
    </Modal>
  );
}

/** Confirms a delete, naming what goes. Mounted only while open. */
function DeleteDialog({ what, onClose, onConfirm }: { what: string; onClose: () => void; onConfirm: () => Promise<string | null> }) {
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const go = async () => {
    setBusy(true);
    setErr(null);
    const msg = await onConfirm();
    if (msg) {
      setErr(msg);
      setBusy(false);
    }
  };
  return (
    <Modal title="Delete login credentials" onClose={() => !busy && onClose()}>
      <p className="text-sm text-gray-700">Delete {what}? Runs no longer get {what.startsWith('all') ? 'these accounts' : 'this account'} from the app.</p>
      {err && (
        <p role="alert" className="mt-3 text-sm text-red-700 break-words">
          {err}
        </p>
      )}
      <div className="flex justify-end gap-2 pt-4">
        <button type="button" className="btn btn-secondary h-9 px-3 text-sm" onClick={onClose} disabled={busy}>
          Cancel
        </button>
        <SubmitButton loading={busy} loadingLabel="Deleting…" disabled={busy} onClick={() => void go()} className="btn btn-danger h-9 px-3 text-sm">
          Delete
        </SubmitButton>
      </div>
    </Modal>
  );
}
