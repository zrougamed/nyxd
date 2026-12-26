import type { SidebarsConfig } from "@docusaurus/plugin-content-docs";

const sidebar: SidebarsConfig = {
  apisidebar: [
    {
      type: "doc",
      id: "reference/api/nyxd-control-api",
    },
    {
      type: "category",
      label: "Containers",
      items: [
        {
          type: "doc",
          id: "reference/api/list-containers",
          label: "List containers",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/run-container",
          label: "Run a container",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/stop-container",
          label: "Stop a container",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/start-container",
          label: "Start a container",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/restart-container",
          label: "Restart a container",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/remove-container",
          label: "Remove a container",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/exec-in-container",
          label: "Run a command",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/kill-container",
          label: "Send a signal",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/container-logs",
          label: "Read logs",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/inspect-container",
          label: "Inspect a container",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/container-stats",
          label: "Resource usage",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/container-archive-get",
          label: "Copy files out",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/container-archive-put",
          label: "Copy files in",
          className: "api-method put",
        },
      ],
    },
    {
      type: "category",
      label: "Images",
      items: [
        {
          type: "doc",
          id: "reference/api/pull-image",
          label: "Pull an image",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/list-images",
          label: "List images",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/inspect-image",
          label: "Inspect an image",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/remove-image",
          label: "Remove an image",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/prune-images",
          label: "Prune unused images",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/tag-image",
          label: "Tag an image",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/push-image",
          label: "Push an image",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/save-images",
          label: "Export images",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/load-images",
          label: "Import images",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/build-image",
          label: "Build an image",
          className: "api-method post",
        },
      ],
    },
    {
      type: "category",
      label: "Compose",
      items: [
        {
          type: "doc",
          id: "reference/api/compose-up",
          label: "Start a stack",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/compose-start",
          label: "Start services",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/compose-restart",
          label: "Restart services",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/compose-stop",
          label: "Stop services",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/compose-down",
          label: "Remove a stack",
          className: "api-method post",
        },
      ],
    },
    {
      type: "category",
      label: "Image updates",
      items: [
        {
          type: "doc",
          id: "reference/api/check-updates",
          label: "Check for updates",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/run-updates",
          label: "Apply updates",
          className: "api-method post",
        },
      ],
    },
    {
      type: "category",
      label: "System",
      items: [
        {
          type: "doc",
          id: "reference/api/ping",
          label: "Ping",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/get-version",
          label: "Daemon version",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/get-info",
          label: "Daemon and host info",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/get-metrics",
          label: "Prometheus metrics",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/system-df",
          label: "Disk usage",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/system-prune",
          label: "Prune unused data",
          className: "api-method post",
        },
        {
          type: "doc",
          id: "reference/api/get-events",
          label: "Stream events",
          className: "api-method get",
        },
        {
          type: "doc",
          id: "reference/api/get-network",
          label: "Network details",
          className: "api-method get",
        },
      ],
    },
  ],
};

export default sidebar.apisidebar;
