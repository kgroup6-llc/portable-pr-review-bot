---
area: security
---
Authentication/authorization gaps, broken access control (missing ownership or tenant checks, insecure direct object references), secrets or tokens in code, logs or images, injection (SQL, shell, command, template), cross-site scripting and output that isn't escaped, cross-site request forgery on state-changing endpoints, path traversal, unsafe deserialization, SSRF, overly broad IAM/RBAC/security groups/network policies, public exposure of private resources, missing encryption in transit or at rest, unpinned or untrusted third-party actions, images or dependencies. When someone untrusted chooses the input, rarity is no excuse.
