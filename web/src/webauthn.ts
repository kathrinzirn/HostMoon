import { apiFetch } from './api';

export function isPasskeySupported(): boolean {
  return (
    typeof window !== 'undefined' &&
    typeof window.PublicKeyCredential !== 'undefined' &&
    typeof navigator !== 'undefined' &&
    !!navigator.credentials
  );
}

function base64urlToBuffer(b64url: string): ArrayBuffer {
  const pad = '='.repeat((4 - (b64url.length % 4)) % 4);
  const b64 = (b64url + pad).replace(/-/g, '+').replace(/_/g, '/');
  const bin = atob(b64);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) {
    bytes[i] = bin.charCodeAt(i);
  }
  return bytes.buffer;
}

function bufferToBase64url(buf: ArrayBuffer | null | undefined): string {
  if (!buf) return '';
  const bytes = new Uint8Array(buf);
  let bin = '';
  for (let i = 0; i < bytes.byteLength; i++) {
    bin += String.fromCharCode(bytes[i]);
  }
  return btoa(bin).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');
}

export async function registerPasskey(name: string): Promise<{ id: string; name: string; created_at: string }> {
  if (!isPasskeySupported()) {
    throw new Error('当前浏览器或页面环境不支持 Passkey（需在 HTTPS 域名下使用）');
  }
  const begin = await apiFetch<{ session_id: string; publicKey: any }>('/api/v1/auth/passkeys/register/begin', {
    method: 'POST',
    body: JSON.stringify({}),
  });

  const pk = begin.publicKey;
  const creationOptions: PublicKeyCredentialCreationOptions = {
    ...pk,
    challenge: base64urlToBuffer(pk.challenge),
    user: {
      ...pk.user,
      id: base64urlToBuffer(pk.user.id),
    },
    excludeCredentials: Array.isArray(pk.excludeCredentials)
      ? pk.excludeCredentials.map((c: any) => ({
          ...c,
          id: base64urlToBuffer(c.id),
        }))
      : [],
  };

  let cred: PublicKeyCredential | null;
  try {
    cred = (await navigator.credentials.create({ publicKey: creationOptions })) as PublicKeyCredential | null;
  } catch (e: any) {
    if (e?.name === 'NotAllowedError') {
      throw new Error('已取消 Passkey 注册或认证超时');
    }
    if (e?.name === 'InvalidStateError') {
      throw new Error('该设备的 Passkey 已绑定，无需重复添加');
    }
    throw new Error(e?.message || '浏览器创建 Passkey 失败');
  }
  if (!cred) {
    throw new Error('未获取到 Passkey 凭据');
  }

  const resp = cred.response as AuthenticatorAttestationResponse;
  const transports = typeof resp.getTransports === 'function' ? resp.getTransports() : undefined;
  const credentialPayload = {
    id: cred.id,
    rawId: bufferToBase64url(cred.rawId),
    type: cred.type,
    authenticatorAttachment: (cred as any).authenticatorAttachment || undefined,
    response: {
      attestationObject: bufferToBase64url(resp.attestationObject),
      clientDataJSON: bufferToBase64url(resp.clientDataJSON),
      ...(transports ? { transports } : {}),
    },
  };

  return apiFetch('/api/v1/auth/passkeys/register/finish', {
    method: 'POST',
    body: JSON.stringify({
      session_id: begin.session_id,
      name: name.trim(),
      credential: credentialPayload,
    }),
  });
}

export async function loginWithPasskey(): Promise<any> {
  if (!isPasskeySupported()) {
    throw new Error('当前浏览器或页面环境不支持 Passkey');
  }
  const begin = await apiFetch<{ session_id: string; publicKey: any }>('/api/v1/auth/passkey/login/begin', {
    method: 'POST',
    skipAuthRedirect: true,
    body: JSON.stringify({}),
  });

  const pk = begin.publicKey;
  const requestOptions: PublicKeyCredentialRequestOptions = {
    ...pk,
    challenge: base64urlToBuffer(pk.challenge),
    allowCredentials: Array.isArray(pk.allowCredentials)
      ? pk.allowCredentials.map((c: any) => ({
          ...c,
          id: base64urlToBuffer(c.id),
        }))
      : [],
  };

  let cred: PublicKeyCredential | null;
  try {
    cred = (await navigator.credentials.get({ publicKey: requestOptions })) as PublicKeyCredential | null;
  } catch (e: any) {
    if (e?.name === 'NotAllowedError') {
      throw new Error('已取消 Passkey 验证或认证超时');
    }
    throw new Error(e?.message || '浏览器 Passkey 认证失败');
  }
  if (!cred) {
    throw new Error('未获取到 Passkey 认证响应');
  }

  const resp = cred.response as AuthenticatorAssertionResponse;
  const credentialPayload = {
    id: cred.id,
    rawId: bufferToBase64url(cred.rawId),
    type: cred.type,
    response: {
      authenticatorData: bufferToBase64url(resp.authenticatorData),
      clientDataJSON: bufferToBase64url(resp.clientDataJSON),
      signature: bufferToBase64url(resp.signature),
      ...(resp.userHandle ? { userHandle: bufferToBase64url(resp.userHandle) } : {}),
    },
  };

  return apiFetch('/api/v1/auth/passkey/login/finish', {
    method: 'POST',
    skipAuthRedirect: true,
    body: JSON.stringify({
      session_id: begin.session_id,
      credential: credentialPayload,
    }),
  });
}

export type ReauthAction = 'passkey_register' | 'passkey_delete' | 'disable_password' | 'enable_password';

export async function reauthWithPassword(action: ReauthAction, password: string): Promise<any> {
  return apiFetch('/api/v1/auth/reauth', {
    method: 'POST',
    body: JSON.stringify({ action, password }),
  });
}

// 通过当前已绑定 Passkey 的 UV 强校验获取同会话、同操作的 5 分钟一次性重新认证证明（P1-05 / G8）
export async function reauthWithPasskey(action: ReauthAction): Promise<any> {
  if (!isPasskeySupported()) {
    throw new Error('当前浏览器不支持 Passkey 重新认证');
  }
  const begin = await apiFetch<{ session_id: string; publicKey: any }>('/api/v1/auth/passkey/reauth/begin', {
    method: 'POST',
    body: JSON.stringify({ action }),
  });

  const pk = begin.publicKey;
  const requestOptions: PublicKeyCredentialRequestOptions = {
    ...pk,
    challenge: base64urlToBuffer(pk.challenge),
    allowCredentials: Array.isArray(pk.allowCredentials)
      ? pk.allowCredentials.map((c: any) => ({
          ...c,
          id: base64urlToBuffer(c.id),
        }))
      : [],
  };

  let cred: PublicKeyCredential | null;
  try {
    cred = (await navigator.credentials.get({ publicKey: requestOptions })) as PublicKeyCredential | null;
  } catch (e: any) {
    if (e?.name === 'NotAllowedError') {
      throw new Error('已取消 Passkey 二次验证或认证超时');
    }
    throw new Error(e?.message || 'Passkey 重新认证失败');
  }
  if (!cred) {
    throw new Error('未获取到 Passkey 重新认证响应');
  }

  const resp = cred.response as AuthenticatorAssertionResponse;
  const credentialPayload = {
    id: cred.id,
    rawId: bufferToBase64url(cred.rawId),
    type: cred.type,
    response: {
      authenticatorData: bufferToBase64url(resp.authenticatorData),
      clientDataJSON: bufferToBase64url(resp.clientDataJSON),
      signature: bufferToBase64url(resp.signature),
      ...(resp.userHandle ? { userHandle: bufferToBase64url(resp.userHandle) } : {}),
    },
  };

  return apiFetch('/api/v1/auth/passkey/reauth/finish', {
    method: 'POST',
    body: JSON.stringify({
      session_id: begin.session_id,
      credential: credentialPayload,
    }),
  });
}

export type PasskeyStepUpAction = 'ssh_grant' | 'ssh_migrate_policy';

export interface PasskeyStepUpResult {
  ok: boolean;
  stepup_token: string;
  expires_at: string;
  action: PasskeyStepUpAction;
  host_id: string;
  target_user?: string;
}

// 绑定 session + action + host_id (+ target_user) 的独立单次 UV Passkey Step-Up 验证（60s TTL）
export async function performPasskeyStepUp(params: {
  action: PasskeyStepUpAction;
  host_id: string;
  target_user?: string;
}): Promise<PasskeyStepUpResult> {
  if (!isPasskeySupported()) {
    throw new Error('当前浏览器或非 HTTPS 环境不支持 Passkey 验证');
  }
  const begin = await apiFetch<{ challenge_id: string; options: any; expires_at: string }>(
    '/api/v1/auth/passkey/stepup/begin',
    {
      method: 'POST',
      body: JSON.stringify(params),
    }
  );

  const pk = begin.options?.publicKey || begin.options;
  const requestOptions: PublicKeyCredentialRequestOptions = {
    ...pk,
    challenge: base64urlToBuffer(pk.challenge),
    allowCredentials: Array.isArray(pk.allowCredentials)
      ? pk.allowCredentials.map((c: any) => ({
          ...c,
          id: base64urlToBuffer(c.id),
        }))
      : [],
  };

  let cred: PublicKeyCredential | null;
  try {
    cred = (await navigator.credentials.get({ publicKey: requestOptions })) as PublicKeyCredential | null;
  } catch (e: any) {
    if (e?.name === 'NotAllowedError') {
      throw new Error('已取消 Passkey 验证或验证超时');
    }
    throw new Error(e?.message || 'Passkey 验证失败');
  }
  if (!cred) {
    throw new Error('未获取到 Passkey 响应');
  }

  const resp = cred.response as AuthenticatorAssertionResponse;
  const credentialPayload = {
    id: cred.id,
    rawId: bufferToBase64url(cred.rawId),
    type: cred.type,
    response: {
      authenticatorData: bufferToBase64url(resp.authenticatorData),
      clientDataJSON: bufferToBase64url(resp.clientDataJSON),
      signature: bufferToBase64url(resp.signature),
      ...(resp.userHandle ? { userHandle: bufferToBase64url(resp.userHandle) } : {}),
    },
  };

  return apiFetch<PasskeyStepUpResult>('/api/v1/auth/passkey/stepup/finish', {
    method: 'POST',
    body: JSON.stringify({
      challenge_id: begin.challenge_id,
      credential: credentialPayload,
    }),
  });
}
