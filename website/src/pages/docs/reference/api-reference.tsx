import type {ReactNode} from 'react';
import {Redirect} from '@docusaurus/router';

// The reference moved to /docs/reference/api.
export default function ApiReferenceRedirect(): ReactNode {
  return <Redirect to="/docs/reference/api" />;
}
