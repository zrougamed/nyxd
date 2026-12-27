import type {ReactNode} from 'react';
import clsx from 'clsx';
import Link from '@docusaurus/Link';
import useDocusaurusContext from '@docusaurus/useDocusaurusContext';
import Layout from '@theme/Layout';
import Heading from '@theme/Heading';

import styles from './index.module.css';

/* ─── Hero ─────────────────────────────────────────────────────────────── */
function Hero() {
  return (
    <header className={styles.hero}>
      {/* Decorative grid */}
      <div className={styles.heroGrid} aria-hidden />
      {/* Glow blobs */}
      <div className={clsx(styles.blob, styles.blobGreen)} aria-hidden />
      <div className={clsx(styles.blob, styles.blobBlue)}  aria-hidden />

      <div className={clsx('container', styles.heroInner)}>
        <div className={styles.heroContent}>
          <Link className={styles.badge} to="/docs/project/release-notes">
            nyxd 1.5 release notes →
          </Link>

          <Heading as="h1" className={styles.heroTitle}>
            Containers on Linux,<br />
            <span className={styles.heroAccent}>without Docker.</span>
          </Heading>

          <p className={styles.heroSubtitle}>
            nyxd is a Linux-native OCI orchestrator built on{' '}
            <code>crun</code>. One daemon runs your containers and Compose
            stacks, without Docker or containerd.
          </p>

          <div className={styles.heroActions}>
            <Link className={clsx('button button--lg', styles.btnPrimary)} to="/get-started">
              Get started
            </Link>
            <Link className={clsx('button button--lg', styles.btnGhost)} to="/docs/reference/api/">
              API reference
            </Link>
            <Link
              className={clsx('button button--lg', styles.btnOutline)}
              href="https://github.com/zrougamed/nyxd">
              GitHub
            </Link>
          </div>
        </div>

        {/* Terminal preview card */}
        <aside className={styles.terminal} aria-label="Quick start example">
          <div className={styles.terminalBar}>
            <span className={clsx(styles.dot, styles.dotRed)}   />
            <span className={clsx(styles.dot, styles.dotYellow)}/>
            <span className={clsx(styles.dot, styles.dotGreen)} />
            <span className={styles.terminalTitle}>nyxd</span>
          </div>
          <pre className={styles.terminalCode}>{
`# install (Linux, macOS)
curl -fsSL https://pkgs.nyxd.io/install.sh | sh

# run a container
nyx run -d --name web -p 8080:80 nginx:alpine

# list running containers
nyx ps`
          }</pre>
        </aside>
      </div>
    </header>
  );
}

/* ─── Stats bar ─────────────────────────────────────────────────────────── */
function StatsBar(): ReactNode {
  const stats = [
    {value: 'crun',    label: 'OCI Runtime'},
    {value: 'native',  label: 'Default network'},
    {value: '1.x',     label: 'Stable API + CLI'},
    {value: 'x86_64, arm64', label: 'Architectures'},
  ];
  return (
    <div className={styles.statsBar}>
      <div className="container">
        <div className={styles.statsGrid}>
          {stats.map(s => (
            <div key={s.value} className={styles.stat}>
              <span className={styles.statValue}>{s.value}</span>
              <span className={styles.statLabel}>{s.label}</span>
            </div>
          ))}
        </div>
      </div>
    </div>
  );
}

/* ─── Feature cards ─────────────────────────────────────────────────────── */
type Feature = {tag: string; title: string; body: string; href: string};

const features: Feature[] = [
  {
    tag: 'RUNTIME',
    title: 'No container runtime stack',
    body: 'nyxd calls crun directly. There is no Docker daemon and no containerd shim.',
    href: '/docs/',
  },
  {
    tag: 'NETWORK',
    title: 'In-process networking',
    body: 'nyxd sets up the bridge, IP addresses and nftables port rules itself. CNI plugins are optional.',
    href: '/docs/operations/networking',
  },
  {
    tag: 'COMPOSE',
    title: 'Compose stacks',
    body: 'nyx compose up runs a subset of the Compose format: services, environment, mounts, depends_on and health checks.',
    href: '/docs/getting-started/usage',
  },
  {
    tag: 'SUPERVISOR',
    title: 'Restarts and health checks',
    body: 'Restart policies with backoff, health checks, and containers that keep running and are re-adopted when the daemon crashes or restarts.',
    href: '/docs/getting-started/usage',
  },
  {
    tag: 'API',
    title: 'HTTP API',
    body: 'Every operation is available over HTTP on a Unix socket, described in OpenAPI 3 and kept compatible for all of 1.x.',
    href: '/docs/reference/stability',
  },
  {
    tag: 'SECURITY',
    title: 'Container hardening',
    body: 'No new privileges, reduced capabilities, a seccomp profile, masked /proc paths, and digest checks on every pull.',
    href: '/docs/operations/security',
  },
];

function Features(): ReactNode {
  return (
    <section className={styles.features}>
      <div className="container">
        <div className={styles.sectionHeader}>
          <Heading as="h2" className={styles.sectionTitle}>
            What nyxd does
          </Heading>
          <p className={styles.sectionSubtitle}>
            It runs containers and Compose stacks on a single Linux host.
            On macOS and Windows it runs in a small Linux VM.
          </p>
        </div>
        <div className={styles.featureGrid}>
          {features.map(f => (
            <Link key={f.title} to={f.href} className={styles.featureCard}>
              <span className={styles.featureTag}>{f.tag}</span>
              <strong className={styles.featureTitle}>{f.title}</strong>
              <p className={styles.featureBody}>{f.body}</p>
              <span className={styles.featureMeta}>Read more</span>
            </Link>
          ))}
        </div>
      </div>
    </section>
  );
}

/* ─── Comparison with Docker ─────────────────────────────────────────────── */
// Medians from docs/project/benchmarks.md; update both together.
const comparison = [
  {label: 'Start a container until it answers', docker: '209 ms', nyxd: '98 ms'},
  {label: 'Run a short command', docker: '250 ms', nyxd: '73 ms'},
  {label: 'Pull the nginx image', docker: '1.38 s', nyxd: '0.94 s'},
  {label: 'Requests per second, with access log', docker: '46,140', nyxd: '57,256'},
  {label: 'Latency at full load, 99th percentile', docker: '5.4 ms', nyxd: '2.5 ms'},
  {label: 'Engine memory when idle', docker: '148 MiB', nyxd: '19 MiB'},
  {label: 'Installed size', docker: '265 MiB', nyxd: '19 MiB'},
];

function Comparison(): ReactNode {
  return (
    <section className={styles.comparison}>
      <div className="container">
        <div className={styles.sectionHeader}>
          <Heading as="h2" className={styles.sectionTitle}>
            Faster and smaller than Docker
          </Heading>
          <p className={styles.sectionSubtitle}>
            nyxd and Docker 29.5.2 with the same nginx workload on virtual
            machines. Load measured with nyxd 1.6.0, the rest with 1.5.0.
          </p>
        </div>
        <table className={styles.comparisonTable}>
          <thead>
            <tr>
              <th scope="col">Measurement</th>
              <th scope="col">Docker</th>
              <th scope="col">nyxd</th>
            </tr>
          </thead>
          <tbody>
            {comparison.map(row => (
              <tr key={row.label}>
                <th scope="row">{row.label}</th>
                <td>{row.docker}</td>
                <td className={styles.comparisonBest}>{row.nyxd}</td>
              </tr>
            ))}
          </tbody>
        </table>
        <p className={styles.comparisonNote}>
          At light load, and without an access log, both have the same
          latency.{' '}
          <Link to="/docs/project/benchmarks">All results and the method</Link>
        </p>
      </div>
    </section>
  );
}

/* ─── CTA ────────────────────────────────────────────────────────────────── */
function Cta(): ReactNode {
  return (
    <section className={styles.cta}>
      <div className="container">
        <div className={styles.ctaInner}>
          <div>
            <Heading as="h2" className={styles.ctaTitle}>
              Install nyxd
            </Heading>
            <p className={styles.ctaBody}>
              Choose your system and run your first container, on Linux, macOS
              or Windows.
            </p>
          </div>
          <div className={styles.ctaActions}>
            <Link className={clsx('button button--lg', styles.btnPrimary)} to="/get-started">
              Get started
            </Link>
            <Link className={clsx('button button--lg', styles.btnGhostDark)} href="https://github.com/zrougamed/nyxd">
              View source
            </Link>
          </div>
        </div>
      </div>
    </section>
  );
}

/* ─── Page ───────────────────────────────────────────────────────────────── */
export default function Home(): ReactNode {
  const {siteConfig} = useDocusaurusContext();
  return (
    <Layout
      title={`${siteConfig.title}: ${siteConfig.tagline}`}
      description="Official documentation for nyxd, the minimal OCI container orchestrator for Linux.">
      <Hero />
      <StatsBar />
      <Features />
      <Comparison />
      <Cta />
    </Layout>
  );
}
