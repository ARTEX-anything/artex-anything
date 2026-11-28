import {
  Bot,
  Brain,
  Bug,
  LayoutDashboard,
  type LucideIcon,
  MessageSquare,
  Network,
  Package,
  Plug,
  Radio,
  ScrollText,
  Settings2,
  ShieldCheck,
  Sparkles,
  Target,
  Wrench,
} from "lucide-react";

// Sidebar navigation config, adapted from ARTEX's navigation/sidebar/sidebar-
// items: ids + urls + icons only — display names live in the `nav` i18n
// namespace (ARTEX hardcoded Chinese titles; we must not hardcode strings).
export type NavBadge = "soon";

export interface NavItem {
  id: string;
  url: string;
  icon: LucideIcon;
  badge?: NavBadge;
}

export interface NavGroup {
  id: string;
  /** Key inside the `nav` namespace for the group label. */
  labelKey: string;
  items: NavItem[];
}

export const NAV_GROUPS: NavGroup[] = [
  {
    id: "function",
    labelKey: "groupFunction",
    items: [
      { id: "dashboard", url: "/function/dashboard", icon: LayoutDashboard },
      { id: "tasks", url: "/function/tasks", icon: Target },
      { id: "chat", url: "/function/chat", icon: MessageSquare },
      { id: "findings", url: "/function/findings", icon: Bug },
      { id: "entities", url: "/function/entities", icon: Network },
      { id: "approvals", url: "/function/approvals", icon: ShieldCheck },
      { id: "packs", url: "/packs", icon: Package },
      { id: "llmRecords", url: "/function/llm-records", icon: Radio },
    ],
  },
  {
    id: "system",
    labelKey: "groupSystem",
    items: [
      { id: "llm", url: "/system/llm", icon: Brain },
      { id: "logs", url: "/system/logs", icon: ScrollText },
      { id: "settings", url: "/system/settings", icon: Settings2 },
      // MCP is fully implemented (registry + user-server CRUD + health).
      { id: "mcp", url: "/system/mcp", icon: Plug },
      // Registry viewers still stub pages — badged honestly.
      { id: "agents", url: "/system/agents", icon: Bot, badge: "soon" },
      { id: "skills", url: "/system/skills", icon: Sparkles, badge: "soon" },
      { id: "tools", url: "/system/tools", icon: Wrench, badge: "soon" },
    ],
  },
];
