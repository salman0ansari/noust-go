// Based on Noust, Copyright (c) 2024-2026 Yago López Prado.
// SPDX-License-Identifier: AGPL-3.0-or-later

package siteplan

import (
	"fmt"
	"strings"
)

const listen = "127.0.0.1:8080"

// Default non-TLS SitePolicy headers. Repeat these in the asset location:
// setting Cache-Control with add_header there replaces inherited add_headers.
const headers = `add_header X-Frame-Options "SAMEORIGIN" always;
    add_header X-Content-Type-Options "nosniff" always;
    add_header Referrer-Policy "strict-origin-when-cross-origin" always;`

// Keep the preview separate from the upstream managed-site marker. Hidden
// segments must lose even when a URL also matches the asset extension regex.
func render(domain, root string) string {
	return fmt.Sprintf(`# Noust static preview only. Do not install.
server {
    listen %[1]s;
    server_name %[2]s;
    server_tokens off;
    access_log off;

    if ($http_host != "%[2]s:8080") { return 404; }
    if ($host != "%[2]s") { return 404; }
    if ($request_method !~ "^(GET|HEAD)$") { return 405; }

    root %[3]s;
    index index.html index.htm;
    autoindex off;

    %[4]s

    gzip on;
    gzip_vary on;
    gzip_proxied any;
    gzip_comp_level 6;
    gzip_types text/plain text/css text/xml application/json application/javascript application/rss+xml application/atom+xml image/svg+xml;

    location ~ /\. {
        deny all;
        access_log off;
        log_not_found off;
    }

    location ~* \.(js|css|png|jpg|jpeg|gif|ico|svg|woff|woff2|ttf|eot)$ {
        expires 1y;
        add_header Cache-Control "public, immutable";
        %[5]s
        access_log off;
        try_files $uri =404;
    }

    location = /index.html {
        try_files $uri =404;
    }

    location / {
        try_files $uri $uri/ /index.html;
    }
}
`, listen, domain, root, headers, strings.ReplaceAll(headers, "\n", "\n    "))
}
