import {useEffect, useState, type ReactNode} from 'react';
import Mermaid from '@theme-original/Mermaid';
import {useColorMode} from '@docusaurus/theme-common';

// The page is hydrated in the default color mode and then switches to the
// visitor's. Drawing in both lets the first result replace the second, so wait
// for the switch, and give each color mode its own instance.
export default function MermaidWrapper(props: {value: string}): ReactNode {
  const {colorMode} = useColorMode();
  const [mounted, setMounted] = useState(false);
  useEffect(() => setMounted(true), []);
  return mounted ? <Mermaid key={colorMode} {...props} /> : null;
}
