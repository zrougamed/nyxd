import type {ReactNode} from 'react';
import Link from '@docusaurus/Link';
import Heading from '@theme/Heading';
import {usePluginData} from '@docusaurus/useGlobalData';

import styles from './styles.module.css';

type Operation = {method: string; path: string; name: string; page: string};
type Group = {id: string; name: string; description: string; operations: Operation[]};

/** Every endpoint of the API by group, read from the OpenAPI file at build time. */
export default function ApiIndex(): ReactNode {
  const {groups} = usePluginData('nyxd-api-index') as {groups: Group[]};
  return (
    <>
      {groups.map((group) => (
        <section key={group.id}>
          <Heading as="h2" id={group.id}>{group.name}</Heading>
          <p>{group.description}.</p>
          <ul className={styles.list}>
            {group.operations.map((op) => (
              <li key={op.page}>
                <Link className={styles.row} to={`/docs/reference/api/${op.page}`}>
                  <span className={`apiMethod apiMethod--${op.method}`}>{op.method}</span>
                  <code className={styles.path}>{op.path}</code>
                  <span className={styles.name}>{op.name}</span>
                </Link>
              </li>
            ))}
          </ul>
        </section>
      ))}
    </>
  );
}
