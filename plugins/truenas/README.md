The TrueNAS plugin catalogues your NAS: its pools, datasets, disks, shares, apps, virtual machines and LXC containers. Each share, app and machine is linked to the datasets it uses, and each pool to its disks. So the catalog shows where your data is, what uses it and what a broken disk or full pool would take down.

If a Marmot pipeline also reads the Docker on your TrueNAS, each app is linked to its containers.

## Before you start

Marmot needs an API key of a user that can only read. In the TrueNAS web interface:

1. Open **Credentials**, **Users** and select **Add**. Enter the username `marmot`, select **TrueNAS Access** with the role **Readonly Admin**, enter a long password and save.
2. Select the user in the list, then **Add API Key**. Give the key any name, save and copy it. TrueNAS shows it once.
3. In Marmot, enter the address of your TrueNAS and the key.

Most TrueNAS servers use a certificate they made themselves, which Marmot can't check. The connection test then shows the certificate's fingerprint. Compare it with the SHA-256 fingerprint your browser shows for the certificate of the TrueNAS web page, and paste it into the form. Marmot sends the key only after the certificate matches. If the certificate changes, the run fails and shows the new fingerprint.

Marmot always connects with encryption, because TrueNAS revokes a key that is sent without it. A key of another user works too, if you enter that user in the advanced settings. When the key can do more than read, the run still succeeds and the server's page in Marmot says so.

## What the links show

A dataset is linked to the shares, apps and machines whose folders or virtual disks are on it. The top dataset of a pool is shown as the pool itself. Datasets that TrueNAS keeps for itself are left out, and what is stored on them is linked to the pool.

TrueNAS shows the folders, ports and images of an app only while it runs. A stopped app loses those facts and is linked only to the pool that apps are kept on.

An app is linked to its containers if your Docker pipeline uses the host name of the TrueNAS server. If that pipeline has a zone, enter it in the advanced settings here.

## When something can't be read

A run ends with a warning when Marmot can't read a part of the server, such as when a pool is offline, the apps service is stopped, no pool is chosen for apps that are still there or the key lacks a right. The warning says which part and why. Marmot reads the rest and keeps what it knew of that part. When it can't reach the server at all, or TrueNAS fails while it answers, the run fails and nothing changes in the catalog.

## What Marmot leaves out

Marmot doesn't store descriptions, comments and notes, the settings of apps, passwords or encryption keys, or what is in your files. When an agent asks what is wrong with the NAS, it sees the text of TrueNAS's own alerts.

A dataset without a snapshot or replication task can still have a backup made in another way, such as a cloud sync task. Marmot doesn't look at those. iSCSI and NVMe targets aren't catalogued either.

## Naming

Everything is named after the host name of the server, and a disk after what TrueNAS itself knows it by, which starts with its serial number. A disk without one can be named after its device, such as `sdd`, and that can change when the server restarts. When you rename the server, set **Name in the catalog** to the old name to keep the same assets. Every new TrueNAS is called `truenas`, so if you have two, rename one or give each pipeline its own **Zone**.

## Supported versions

TrueNAS 25.10 and 27. TrueNAS 25.04 signs in the same way and should work, but its public API reference doesn't describe every call Marmot makes. Versions before 25.04 and TrueNAS CORE don't work. LXC containers are catalogued from TrueNAS 27 on, because earlier versions don't offer them to other programs.
