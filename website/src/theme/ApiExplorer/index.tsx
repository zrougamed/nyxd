import type {ReactNode} from 'react';
import CodeBlock from '@theme/CodeBlock';
import TabItem from '@theme/TabItem';
import Tabs from '@theme/Tabs';

type Sample = {label: string; source: string};
type Item = {
  'x-codeSamples'?: Sample[];
  responses?: Record<string, {content?: Record<string, {example?: unknown}>}>;
};

const SOCKET = '/run/nyxd/nyxd.sock';
const ROOTLESS_SOCKET = '"$XDG_RUNTIME_DIR/nyxd/nyxd.sock"';

/**
 * The right column of an API page. It replaces the theme's request form: the
 * API is on a Unix socket, which a browser cannot open, so the form could not
 * send anything. The samples come from x-codeSamples in the OpenAPI file.
 */
export default function ApiExplorer({item}: {item: Item}): ReactNode {
  const samples = item['x-codeSamples'] ?? [];
  const curl = samples.find((s) => s.label === 'curl')?.source.trimEnd();
  const nyx = samples.find((s) => s.label === 'nyx')?.source.trimEnd();
  const example = item.responses?.['200']?.content?.['application/json']?.example;
  if (!curl) {
    return null;
  }
  return (
    <div className="apiSamples">
      <h2 className="apiSamples__title">Example request</h2>
      <Tabs groupId="nyxd-client">
        <TabItem value="curl" label="curl">
          <CodeBlock language="bash">{curl}</CodeBlock>
        </TabItem>
        <TabItem value="rootless" label="curl, rootless">
          <CodeBlock language="bash">{curl.replace(SOCKET, ROOTLESS_SOCKET)}</CodeBlock>
        </TabItem>
        <TabItem value="nyx" label="nyx">
          {nyx ? <CodeBlock language="bash">{nyx}</CodeBlock> : <p>nyx has no command for this call.</p>}
        </TabItem>
      </Tabs>
      {example !== undefined && (
        <>
          <h2 className="apiSamples__title">Example response</h2>
          <CodeBlock language="json">{JSON.stringify(example, null, 2)}</CodeBlock>
        </>
      )}
    </div>
  );
}
