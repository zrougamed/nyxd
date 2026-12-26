import {readFile} from 'node:fs/promises';
import path from 'node:path';
import type {LoadContext, Plugin} from '@docusaurus/types';

const yaml = require('js-yaml') as {load(text: string): unknown};

type Operation = {tags: string[]; summary: string; operationId: string};
type Spec = {
  tags: {name: string; description: string; 'x-displayName': string}[];
  paths: Record<string, Record<string, Operation>>;
};

const METHODS = ['get', 'put', 'post', 'delete', 'patch'];

/** The page docusaurus-plugin-openapi-docs writes for an operation: systemDF becomes system-df. */
const pageOf = (operationId: string): string =>
  operationId.replace(/([a-z])([A-Z])/g, '$1-$2').toLowerCase();

/** Gives the API landing page the endpoints of static/openapi.yaml, by tag. */
export default function apiIndex(context: LoadContext): Plugin<Spec> {
  const file = path.join(context.siteDir, 'static/openapi.yaml');
  return {
    name: 'nyxd-api-index',
    getPathsToWatch: () => [file],
    loadContent: async () => yaml.load(await readFile(file, 'utf8')) as Spec,
    async contentLoaded({content, actions}) {
      const operations = Object.entries(content.paths).flatMap(([route, item]) =>
        METHODS.filter((method) => item[method]).map((method) => ({
          tag: item[method].tags[0],
          method,
          path: route,
          name: item[method].summary,
          page: pageOf(item[method].operationId),
        })),
      );
      actions.setGlobalData({
        groups: content.tags.map((tag) => ({
          id: tag.name,
          name: tag['x-displayName'],
          description: tag.description,
          operations: operations.filter((op) => op.tag === tag.name).map(({tag: _, ...op}) => op),
        })),
      });
    },
  };
}
