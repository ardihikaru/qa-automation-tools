import { Fragment, ReactNode, useEffect, useState } from 'react';
import { NavLink, useLocation } from 'react-router-dom';
import {
  DollarSign,
  X,
  ChevronDown,
  Zap,
  GitBranch,
  Brain,
  Bot,
  ScrollText,
  History as HistoryIcon,
  Archive as ArchiveIcon,
} from 'lucide-react';
import { useAuth } from '../auth/AuthContext';
import TopBar from './TopBar';
import { TopBarProvider } from './pageHeader';
import ImpersonationBanner from './ImpersonationBanner';
import PageTransition from './PageTransition';
import BuildInfo from './BuildInfo';
import { LogoMark, ArchitectureIcon, ProductsIcon } from './icons';

interface LayoutProps {
  children: ReactNode;
}

/** Daily work. */
const mainNav = [
  { path: '/products', label: 'Products', icon: ProductsIcon },
  { path: '/history', label: 'Run history', icon: HistoryIcon },
  { path: '/navigation', label: 'Navigation map', icon: GitBranch },
  { path: '/settings', label: 'Configuration', icon: ArchitectureIcon },
];

/** Rarely needed pages: folded under "More" (closed by default). Their routes are unchanged. */
const moreNav = [
  { path: '/cost', label: 'Cost Analytics', icon: DollarSign },
  { path: '/learning', label: 'Learning', icon: Brain },
  { path: '/agents', label: 'Agents', icon: Bot },
  { path: '/rules', label: 'Rules', icon: ScrollText },
  { path: '/skills', label: 'Skills', icon: Zap },
  { path: '/archive', label: 'Archive', icon: ArchiveIcon },
];

const navItems = [...mainNav, ...moreNav];
const inSection = (pathname: string, path: string) => pathname === path || pathname.startsWith(`${path}/`);

/** Nav label of the longest nav path that prefixes `pathname` (the default page title). */
function navTitle(pathname: string): string {
  let best: (typeof navItems)[number] | undefined;
  for (const item of navItems) {
    if (inSection(pathname, item.path) && (!best || item.path.length > best.path.length)) best = item;
  }
  return best?.label ?? 'QA Dashboard';
}

export default function Layout({ children }: LayoutProps) {
  const [sidebarOpen, setSidebarOpen] = useState(false);
  const { pathname } = useLocation();
  const { language } = useAuth();
  const inMore = moreNav.some((i) => inSection(pathname, i.path));
  const [moreOpen, setMoreOpen] = useState(inMore);
  // Landing on a folded page (a link or bookmark) opens the group, so the active item is visible.
  useEffect(() => {
    if (inMore) setMoreOpen(true);
  }, [inMore]);

  const navLink = (item: (typeof navItems)[number]) => (
    <NavLink
      key={item.path}
      to={item.path}
      className={({ isActive }) => `
        flex items-center gap-3 px-4 py-3 rounded-lg mb-1
        transition-colors duration-150 ease-out-strong
        ${isActive ? 'bg-primary-600 text-white' : 'text-gray-300 hover:bg-gray-800 hover:text-white'}
      `}
      onClick={() => setSidebarOpen(false)}
    >
      <item.icon className="w-5 h-5" />
      {item.label}
    </NavLink>
  );

  return (
    <TopBarProvider>
      <div className="min-h-screen flex">
        {sidebarOpen && (
          <div
            className="fixed inset-0 bg-black bg-opacity-50 z-40 lg:hidden"
            onClick={() => setSidebarOpen(false)}
          />
        )}

        <aside
          className={`
          fixed lg:static inset-y-0 left-0 z-50
          w-64 bg-gray-900 text-white
          flex flex-col
          transform transition-transform duration-200
          lg:translate-x-0
          ${sidebarOpen ? 'translate-x-0' : '-translate-x-full'}
        `}
        >
          <div className="flex items-center justify-between p-4 border-b border-gray-800">
            <div className="text-xl font-bold flex items-center gap-2">
              <LogoMark className="w-7 h-7 text-primary-400" />
              QA Dashboard
            </div>
            <button type="button" className="lg:hidden" onClick={() => setSidebarOpen(false)} aria-label="Close menu">
              <X className="w-6 h-6" aria-hidden="true" />
            </button>
          </div>

          <nav className="p-4 flex-1 overflow-y-auto">
            {mainNav.map(navLink)}
            <button
              type="button"
              aria-expanded={moreOpen}
              aria-controls="nav-more"
              onClick={() => setMoreOpen((o) => !o)}
              className="w-full flex items-center gap-3 px-4 py-3 rounded-lg mb-1 text-gray-400 hover:bg-gray-800 hover:text-white transition-colors duration-150 ease-out-strong"
            >
              <ChevronDown className={`w-5 h-5 transition-transform duration-150 ease-out-strong ${moreOpen ? '' : '-rotate-90'}`} aria-hidden="true" />
              More
            </button>
            <div id="nav-more" hidden={!moreOpen}>
              {moreNav.map(navLink)}
            </div>
          </nav>

          <BuildInfo />
        </aside>

        <div className="flex-1 min-w-0 flex flex-col min-h-screen">
          <ImpersonationBanner />
          <TopBar fallbackTitle={navTitle(pathname)} onMenu={() => setSidebarOpen(true)} />

          <main className="flex-1 w-full min-w-0 p-6">
            {/* A language change remounts the page, so every knowledge fetch runs again with the new ?lang. */}
            <PageTransition>
              <Fragment key={language}>{children}</Fragment>
            </PageTransition>
          </main>
        </div>
      </div>
    </TopBarProvider>
  );
}
