import type {ReactNode} from 'react';

/** Method and path. The host is left out: only the socket decides where a call goes. */
export default function MethodEndpoint({method, path}: {method: string; path: string}): ReactNode {
  return (
    <p className="apiEndpoint">
      <span className={`apiMethod apiMethod--${method}`}>{method}</span>
      <code>{path}</code>
    </p>
  );
}
